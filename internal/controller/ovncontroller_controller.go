/*
Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	netattdefv1 "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	topologyv1 "github.com/openstack-k8s-operators/infra-operator/apis/topology/v1beta1"
	"github.com/openstack-k8s-operators/lib-common/modules/common"
	"github.com/openstack-k8s-operators/lib-common/modules/common/annotations"
	"github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/configmap"
	"github.com/openstack-k8s-operators/lib-common/modules/common/daemonset"
	"github.com/openstack-k8s-operators/lib-common/modules/common/env"
	"github.com/openstack-k8s-operators/lib-common/modules/common/helper"
	"github.com/openstack-k8s-operators/lib-common/modules/common/job"
	"github.com/openstack-k8s-operators/lib-common/modules/common/labels"
	nad "github.com/openstack-k8s-operators/lib-common/modules/common/networkattachment"
	common_rbac "github.com/openstack-k8s-operators/lib-common/modules/common/rbac"
	"github.com/openstack-k8s-operators/lib-common/modules/common/service"
	"github.com/openstack-k8s-operators/lib-common/modules/common/tls"
	"github.com/openstack-k8s-operators/lib-common/modules/common/util"
	ovnv1 "github.com/openstack-k8s-operators/ovn-operator/api/v1beta1"
	"github.com/openstack-k8s-operators/ovn-operator/internal/ovncontroller"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
)

// GetLogger returns a logger object with a prefix of "controller.name" and additional controller context fields
func (r *OVNControllerReconciler) GetLogger(ctx context.Context) logr.Logger {
	return log.FromContext(ctx).WithName("Controllers").WithName("OVNController")
}

// OVNControllerReconciler reconciles a OVNController object
type OVNControllerReconciler struct {
	client.Client
	Kclient kubernetes.Interface
	Scheme  *runtime.Scheme
}

// GetClient -
func (r *OVNControllerReconciler) GetClient() client.Client {
	return r.Client
}

//+kubebuilder:rbac:groups=ovn.openstack.org,resources=ovncontrollers,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=ovn.openstack.org,resources=ovncontrollers/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=ovn.openstack.org,resources=ovncontrollers/finalizers,verbs=update;patch
//+kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch;create;update;patch;delete;
//+kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;update;patch;delete;
//+kubebuilder:rbac:groups=core,resources=pods,verbs=delete;get;list;watch;
//+kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;update;patch;delete;
//+kubebuilder:rbac:groups=apps,resources=daemonsets,verbs=create;delete;get;list;patch;update;watch
//+kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;patch;update;delete;
//+kubebuilder:rbac:groups=ovn.openstack.org,resources=ovndbclusters,verbs=get;list;watch;
//+kubebuilder:rbac:groups=k8s.cni.cncf.io,resources=network-attachment-definitions,verbs=create;delete;get;list;patch;update;watch

// service account, role, rolebinding
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="rbac.authorization.k8s.io",resources=roles,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="rbac.authorization.k8s.io",resources=rolebindings,verbs=get;list;watch;create;update;patch
// service account permissions that are needed to grant permission to the above
// +kubebuilder:rbac:groups="security.openshift.io",resourceNames=anyuid;privileged,resources=securitycontextconstraints,verbs=use
// +kubebuilder:rbac:groups=topology.openstack.org,resources=topologies,verbs=get;list;watch;update

// Reconcile reconciles the OVNController CR to deploy OVN controller pods
func (r *OVNControllerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, _err error) {
	Log := r.GetLogger(ctx)

	// Fetch OVNController instance
	instance := &ovnv1.OVNController{}
	err := r.Get(ctx, req.NamespacedName, instance)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			// Request object not found, could have been deleted after reconcile request.
			// Owned objects are automatically garbage collected.
			// For additional cleanup logic use finalizers. Return and don't requeue.
			return ctrl.Result{}, nil
		}
		// Error reading the object - requeue the request.
		return ctrl.Result{}, err
	}

	helper, err := helper.NewHelper(
		instance,
		r.Client,
		r.Kclient,
		r.Scheme,
		Log,
	)
	if err != nil {
		return ctrl.Result{}, err
	}
	//
	// initialize status
	//
	isNewInstance := instance.Status.Conditions == nil
	if isNewInstance {
		instance.Status.Conditions = condition.Conditions{}
	}

	// Save a copy of the condtions so that we can restore the LastTransitionTime
	// when a condition's state doesn't change.
	savedConditions := instance.Status.Conditions.DeepCopy()

	// Always patch the instance status when exiting this function so we can persist any changes.
	defer func() {
		// Don't update the status, if reconciler Panics
		if r := recover(); r != nil {
			Log.Info(fmt.Sprintf("panic during reconcile %v\n", r))
			panic(r)
		}
		// update the Ready condition based on the sub conditions
		if instance.Status.Conditions.AllSubConditionIsTrue() {
			instance.Status.Conditions.MarkTrue(
				condition.ReadyCondition, condition.ReadyMessage)
		} else {
			// something is not ready so reset the Ready condition
			instance.Status.Conditions.MarkUnknown(
				condition.ReadyCondition, condition.InitReason, condition.ReadyInitMessage)
			// and recalculate it based on the state of the rest of the conditions
			instance.Status.Conditions.Set(
				instance.Status.Conditions.Mirror(condition.ReadyCondition))
		}
		condition.RestoreLastTransitionTimes(&instance.Status.Conditions, savedConditions)
		err := helper.PatchInstance(ctx, instance)
		if err != nil {
			_err = err
			return
		}
	}()

	// initialize conditions used later as Status=Unknown
	cl := condition.CreateList(
		condition.UnknownCondition(condition.InputReadyCondition, condition.InitReason, condition.InputReadyInitMessage),
		condition.UnknownCondition(condition.ServiceConfigReadyCondition, condition.InitReason, condition.ServiceConfigReadyInitMessage),
		condition.UnknownCondition(condition.NetworkAttachmentsReadyCondition, condition.InitReason, condition.NetworkAttachmentsReadyInitMessage),
		condition.UnknownCondition(condition.DeploymentReadyCondition, condition.InitReason, condition.DeploymentReadyInitMessage),
		condition.UnknownCondition(condition.ServiceAccountReadyCondition, condition.InitReason, condition.ServiceAccountReadyInitMessage),
		condition.UnknownCondition(condition.RoleReadyCondition, condition.InitReason, condition.RoleReadyInitMessage),
		condition.UnknownCondition(condition.RoleBindingReadyCondition, condition.InitReason, condition.RoleBindingReadyInitMessage),
		condition.UnknownCondition(condition.TLSInputReadyCondition, condition.InitReason, condition.InputReadyInitMessage),
	)

	// Init Topology condition if there's a reference
	if instance.Spec.TopologyRef != nil {
		c := condition.UnknownCondition(condition.TopologyReadyCondition, condition.InitReason, condition.TopologyReadyInitMessage)
		cl.Set(c)
	}
	instance.Status.Conditions.Init(&cl)
	instance.Status.ObservedGeneration = instance.Generation

	// If we're not deleting this and the service object doesn't have our finalizer, add it.
	if instance.DeletionTimestamp.IsZero() && controllerutil.AddFinalizer(instance, helper.GetFinalizer()) || isNewInstance {
		return ctrl.Result{}, nil
	}

	if instance.Status.Hash == nil {
		instance.Status.Hash = map[string]string{}
	}
	if instance.Status.NetworkAttachments == nil {
		instance.Status.NetworkAttachments = map[string][]string{}
	}

	// Handle service delete
	if !instance.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, instance, helper)
	}

	// Handle non-deleted clusters
	return r.reconcileNormal(ctx, instance, helper)
}

// SetupWithManager sets up the controller with the Manager.
func (r *OVNControllerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	crs := &ovnv1.OVNControllerList{}
	// index caBundleSecretNameField
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &ovnv1.OVNController{}, caBundleSecretNameField, func(rawObj client.Object) []string {
		// Extract the secret name from the spec, if one is provided
		cr := rawObj.(*ovnv1.OVNController)
		if cr.Spec.TLS.CaBundleSecretName == "" {
			return nil
		}
		return []string{cr.Spec.TLS.CaBundleSecretName}
	}); err != nil {
		return err
	}

	// index tlsField
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &ovnv1.OVNController{}, tlsField, func(rawObj client.Object) []string {
		// Extract the secret name from the spec, if one is provided
		cr := rawObj.(*ovnv1.OVNController)
		if cr.Spec.TLS.SecretName == nil {
			return nil
		}
		return []string{*cr.Spec.TLS.SecretName}
	}); err != nil {
		return err
	}

	// index metricsTLSField
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &ovnv1.OVNController{}, metricsTLSField, func(rawObj client.Object) []string {
		// Extract the metrics TLS secret name from the spec, if one is provided
		cr := rawObj.(*ovnv1.OVNController)
		if cr.Spec.MetricsTLS.SecretName == nil {
			return nil
		}
		return []string{*cr.Spec.MetricsTLS.SecretName}
	}); err != nil {
		return err
	}

	// index topologyField
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &ovnv1.OVNController{}, topologyField, func(rawObj client.Object) []string {
		// Extract the topology name from the spec, if one is provided
		cr := rawObj.(*ovnv1.OVNController)
		if cr.Spec.TopologyRef == nil {
			return nil
		}
		return []string{cr.Spec.TopologyRef.Name}
	}); err != nil {
		return err
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&ovnv1.OVNController{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&batchv1.Job{}).
		Owns(&netattdefv1.NetworkAttachmentDefinition{}).
		Owns(&appsv1.DaemonSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Watches(&ovnv1.OVNDBCluster{}, handler.EnqueueRequestsFromMapFunc(ovnv1.OVNCRNamespaceMapFunc(crs, mgr.GetClient()))).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForSrc),
			builder.WithPredicates(predicate.ResourceVersionChangedPredicate{}),
		).
		Watches(&topologyv1.Topology{},
			handler.EnqueueRequestsFromMapFunc(r.findObjectsForSrc),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func (r *OVNControllerReconciler) findObjectsForSrc(ctx context.Context, src client.Object) []reconcile.Request {
	requests := []reconcile.Request{}

	Log := r.GetLogger(ctx)

	for _, field := range allWatchFields {
		crList := &ovnv1.OVNControllerList{}
		listOps := &client.ListOptions{
			FieldSelector: fields.OneTermEqualSelector(field, src.GetName()),
			Namespace:     src.GetNamespace(),
		}
		err := r.List(ctx, crList, listOps)
		if err != nil {
			Log.Error(err, fmt.Sprintf("listing %s for field: %s - %s", crList.GroupVersionKind().Kind, field, src.GetNamespace()))
			return requests
		}

		for _, item := range crList.Items {
			Log.Info(fmt.Sprintf("input source %s changed, reconcile: %s - %s", src.GetName(), item.GetName(), item.GetNamespace()))

			requests = append(requests,
				reconcile.Request{
					NamespacedName: types.NamespacedName{
						Name:      item.GetName(),
						Namespace: item.GetNamespace(),
					},
				},
			)
		}
	}

	return requests
}

func (r *OVNControllerReconciler) reconcileDelete(ctx context.Context, instance *ovnv1.OVNController, helper *helper.Helper) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)

	Log.Info("Reconciling Service delete")

	// Remove finalizer on the Topology CR
	if ctrlResult, err := topologyv1.EnsureDeletedTopologyRef(
		ctx,
		helper,
		instance.Status.LastAppliedTopology,
		instance.Name,
	); err != nil {
		return ctrlResult, err
	}
	// Service is deleted so remove the finalizer.
	controllerutil.RemoveFinalizer(instance, helper.GetFinalizer())
	Log.Info("Reconciled Service delete successfully")

	return ctrl.Result{}, nil
}

func (r *OVNControllerReconciler) reconcileInit(
	ctx context.Context,
) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)

	Log.Info("Reconciling Service init")

	// TODO(slaweq):
	// * read status of the external IDs
	// * if external IDs are different than required once, change them
	Log.Info("Reconciled Service init successfully")
	return ctrl.Result{}, nil
}

func (r *OVNControllerReconciler) reconcileUpdate(ctx context.Context) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)

	Log.Info("Reconciling Service update")

	Log.Info("Reconciled Service update successfully")
	return ctrl.Result{}, nil
}

func (r *OVNControllerReconciler) reconcileUpgrade(ctx context.Context) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)

	Log.Info("Reconciling Service upgrade")

	Log.Info("Reconciled Service upgrade successfully")
	return ctrl.Result{}, nil
}

func (r *OVNControllerReconciler) reconcileNormal(ctx context.Context, instance *ovnv1.OVNController, helper *helper.Helper) (ctrl.Result, error) {
	Log := r.GetLogger(ctx)

	Log.Info("Reconciling Service")

	// Service account, role, binding
	rbacRules := []rbacv1.PolicyRule{
		{
			APIGroups:     []string{"security.openshift.io"},
			ResourceNames: []string{"anyuid", "privileged"},
			Resources:     []string{"securitycontextconstraints"},
			Verbs:         []string{"use"},
		},
	}
	rbacResult, err := common_rbac.ReconcileRbac(ctx, helper, instance, rbacRules)
	if err != nil {
		return rbacResult, err
	} else if (rbacResult != ctrl.Result{}) {
		return rbacResult, nil
	}

	// ConfigMap
	configMapVars := make(map[string]env.Setter)
	TLSConfigMapVars := make(map[string]env.Setter)
	// ConfigMap for metrics daemonset
	metricsConfigMapVars := make(map[string]env.Setter)

	instance.Status.Conditions.MarkTrue(condition.InputReadyCondition, condition.InputReadyMessage)

	//
	// TLS input validation
	//
	// Validate the CA cert secret if provided
	if instance.Spec.TLS.CaBundleSecretName != "" {
		hash, err := tls.ValidateCACertSecret(
			ctx,
			helper.GetClient(),
			types.NamespacedName{
				Name:      instance.Spec.TLS.CaBundleSecretName,
				Namespace: instance.Namespace,
			},
		)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				// Since the CA cert secret should have been manually created by the user and provided in the spec,
				// we treat this as a warning because it means that the service will not be able to start.
				instance.Status.Conditions.Set(condition.FalseCondition(
					condition.TLSInputReadyCondition,
					condition.ErrorReason,
					condition.SeverityWarning,
					condition.TLSInputReadyWaitingMessage, instance.Spec.TLS.CaBundleSecretName))
				return ctrl.Result{}, nil
			}
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.TLSInputReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.TLSInputErrorMessage,
				err.Error()))
			return ctrl.Result{}, err
		}

		if hash != "" {
			TLSConfigMapVars[tls.CABundleKey] = env.SetValue(hash)
		}
	}

	// Validate service cert secret
	if instance.Spec.TLS.Enabled() {
		hash, err := instance.Spec.TLS.ValidateCertSecret(ctx, helper, instance.Namespace)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				instance.Status.Conditions.Set(condition.FalseCondition(
					condition.TLSInputReadyCondition,
					condition.RequestedReason,
					condition.SeverityInfo,
					condition.TLSInputReadyWaitingMessage, err.Error()))
				return ctrl.Result{}, nil
			}
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.TLSInputReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.TLSInputErrorMessage,
				err.Error()))
			return ctrl.Result{}, err
		}
		TLSConfigMapVars[tls.TLSHashName] = env.SetValue(hash)
	}

	//
	// Metrics TLS input validation (if metrics are enabled)
	//
	if instance.Spec.ExporterImage != "" && (instance.Spec.MetricsEnabled == nil || *instance.Spec.MetricsEnabled) {

		// Validate metrics cert secret
		if instance.Spec.MetricsTLS.Enabled() {
			hash, err := instance.Spec.MetricsTLS.ValidateCertSecret(ctx, helper, instance.Namespace)
			if err != nil {
				if k8s_errors.IsNotFound(err) {
					instance.Status.Conditions.Set(condition.FalseCondition(
						condition.TLSInputReadyCondition,
						condition.RequestedReason,
						condition.SeverityInfo,
						condition.TLSInputReadyWaitingMessage, err.Error()))
					return ctrl.Result{}, nil
				}
				instance.Status.Conditions.Set(condition.FalseCondition(
					condition.TLSInputReadyCondition,
					condition.ErrorReason,
					condition.SeverityWarning,
					condition.TLSInputErrorMessage,
					err.Error()))
				return ctrl.Result{}, err
			}
			metricsConfigMapVars[tls.TLSHashName+"_metrics"] = env.SetValue(hash)
		}
	}
	// all cert input checks out so report InputReady
	instance.Status.Conditions.MarkTrue(condition.TLSInputReadyCondition, condition.InputReadyMessage)
	OVNConfigMapVars := make(map[string]env.Setter)

	// Need to merge configMapVars with TLSMapVars to create OVNInputHash
	for k, v := range TLSConfigMapVars {
		OVNConfigMapVars[k] = v
	}
	for k, v := range OVNConfigMapVars {
		OVNConfigMapVars[k] = v
	}

	//
	// create Configmap required for OVNController input
	// - %-scripts configmap holding scripts to e.g. bootstrap the service
	//
	err = r.generateServiceConfigMaps(ctx, helper, instance, &OVNConfigMapVars)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.ServiceConfigReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.ServiceConfigReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	}

	//
	// create hash over all the different input resources to identify if any those changed
	// and a restart/recreate is required.
	//
	OVNinputHash, OVNhashChanged, OVNerr := r.createHashOfInputHashes(ctx, instance, OVNConfigMapVars, ovnv1.OVNInputHash)
	OVSinputHash, OVShashChanged, OVSerr := r.createHashOfInputHashes(ctx, instance, configMapVars, ovnv1.OVSInputHash)
	if OVNerr != nil || OVSerr != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.ServiceConfigReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.ServiceConfigReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	}
	if OVNhashChanged || OVShashChanged {
		// Hash changed and instance status should be updated (which will be done by main defer func),
		// so we need to return and reconcile again
		return ctrl.Result{}, nil
	}

	// TODO(slaweq): configure service (ovn controller and ovs settings)
	instance.Status.Conditions.MarkTrue(condition.ServiceConfigReadyCondition, condition.ServiceConfigReadyMessage)

	//
	// TODO check when/if Init, Update, or Upgrade should/could be skipped
	//

	ovnServiceLabels := map[string]string{
		common.AppSelector: ovnv1.ServiceNameOVNController,
	}

	ovsServiceLabels := map[string]string{
		common.AppSelector: ovnv1.ServiceNameOVS,
	}

	// Create or Update additional Physical Network Attachments
	// network to attach to
	networkAttachments := []string{}
	networkAttachmentsNoPhysNet := []string{}
	if instance.Spec.NetworkAttachment != "" {
		networkAttachments = append(networkAttachments, instance.Spec.NetworkAttachment)
		networkAttachmentsNoPhysNet = append(networkAttachmentsNoPhysNet, instance.Spec.NetworkAttachment)
	}

	networkAttachments, err = ovncontroller.CreateOrUpdateAdditionalNetworks(ctx, helper, instance, ovsServiceLabels, networkAttachments)

	if err != nil {
		Log.Info(fmt.Sprintf("Failed to create additional networks: %s", err))
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.NetworkAttachmentsReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.NetworkAttachmentsReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	}

	nadList := []netattdefv1.NetworkAttachmentDefinition{}
	for _, netAtt := range networkAttachments {
		nad, err := nad.GetNADWithName(ctx, helper, netAtt, instance.Namespace)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				// Since the net-attach-def CR should have been manually created by the user and referenced in the spec,
				// we treat this as a warning because it means that the service will not be able to start.
				Log.Info(fmt.Sprintf("network-attachment-definition %s not found", netAtt))
				instance.Status.Conditions.Set(condition.FalseCondition(
					condition.NetworkAttachmentsReadyCondition,
					condition.ErrorReason,
					condition.SeverityWarning,
					condition.NetworkAttachmentsReadyWaitingMessage,
					netAtt))
				return ctrl.Result{RequeueAfter: time.Second * 10}, nil
			}
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.NetworkAttachmentsReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.NetworkAttachmentsReadyErrorMessage,
				err.Error()))
			return ctrl.Result{}, err
		}

		if nad != nil {
			nadList = append(nadList, *nad)
		}
	}

	serviceAnnotations, err := nad.EnsureNetworksAnnotation(nadList)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to create network annotation from %s: %w",
			networkAttachments, err)
	}

	// Handle service init
	ctrlResult, err := r.reconcileInit(ctx)
	if err != nil {
		return ctrlResult, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	// Handle service update
	ctrlResult, err = r.reconcileUpdate(ctx)
	if err != nil {
		return ctrlResult, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	// Handle service upgrade
	ctrlResult, err = r.reconcileUpgrade(ctx)
	if err != nil {
		return ctrlResult, err
	} else if (ctrlResult != ctrl.Result{}) {
		return ctrlResult, nil
	}

	//
	// Handle Topology
	//
	topology, err := ensureTopology(
		ctx,
		helper,
		instance,      // topologyHandler
		instance.Name, // finalizer
		&instance.Status.Conditions,
		labels.GetLabelSelector(ovnServiceLabels),
	)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.TopologyReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.TopologyReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, fmt.Errorf("waiting for Topology requirements: %w", err)
	}

	// Define a new DaemonSet object for OVNController
	ovnDaemonSet, err := ovncontroller.CreateOVNDaemonSet(instance, OVNinputHash, ovnServiceLabels, topology)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.DeploymentReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.DeploymentReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	}
	dset := daemonset.NewDaemonSet(
		ovnDaemonSet,
		time.Duration(5)*time.Second,
	)

	ctrlResult, err = dset.CreateOrPatch(ctx, helper)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.DeploymentReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.DeploymentReadyErrorMessage,
			err.Error()))
		return ctrlResult, err
	} else if (ctrlResult != ctrl.Result{}) {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.DeploymentReadyCondition,
			condition.RequestedReason,
			condition.SeverityInfo,
			condition.DeploymentReadyRunningMessage))
		return ctrlResult, nil
	}

	instance.Status.DesiredNumberScheduled = dset.GetDaemonSet().Status.DesiredNumberScheduled
	instance.Status.NumberReady = dset.GetDaemonSet().Status.NumberReady

	hardenedOVS, exists, err := annotations.GetBoolFromAnnotation(
		instance.GetAnnotations(), ovnv1.OVNHardenedOVSSecurityContextLabel)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.ServiceConfigReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.ServiceConfigReadyErrorMessage,
			err.Error()))
		return ctrl.Result{}, err
	}
	if !exists {
		hardenedOVS = false
	}
	Log.Info("Reconciling OVS DaemonSet security context mode", "hardenedOVS", hardenedOVS)

	// Hash of the OVS network config (networkAttachment, nicMappings,
	// bondConfiguration), set as NETWORK_HASH in the OVS pods.
	// With the OnDelete update strategy the OVS pods aren't recreated on
	// daemonset changes: image/config changes are applied when the user
	// deletes the pods, but network changes must still be applied, so the
	// operator deletes the pods with an outdated NETWORK_HASH one at a time.
	// With RollingUpdate the NETWORK_HASH change in the pod template already
	// makes Kubernetes roll the pods.
	ovsOnDelete := instance.Spec.IsOVSUpdateStrategyOnDelete()
	networkChangeHashData := map[string]interface{}{
		"networkAttachment": instance.Spec.NetworkAttachment,
		"nicMappings":       instance.Spec.NicMappings,
		"bondConfig":        instance.Spec.BondConfiguration,
	}

	// Check if networkHash changed
	networkHash, netHashChange, replaceMissingHash, netErr := r.createHashOfNetworkHashes(ctx, r.Client, instance, networkChangeHashData)
	if netErr != nil {
		Log.Info(fmt.Sprintf("Error on create Hash of network: %s", netErr))
		return ctrlResult, netErr
	}
	isOutdatedPod := func(pod *corev1.Pod) bool {
		return isOVSPodNetworkOutdated(pod, networkHash, replaceMissingHash)
	}

	// if the hash have changed, after ovsdset resources have been updated, it needs to kill all
	// pods that still have old hash

	// Define a new DaemonSet object for OVS (ovsdb-server + ovs-vswitchd)
	ovsdset := daemonset.NewDaemonSet(
		ovncontroller.CreateOVSDaemonSet(instance, OVSinputHash, networkHash, ovsServiceLabels, serviceAnnotations, topology, hardenedOVS),
		time.Duration(5)*time.Second,
	)

	ctrlResult, err = ovsdset.CreateOrPatch(ctx, helper)
	if err != nil {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.DeploymentReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.DeploymentReadyErrorMessage,
			err.Error()))
		return ctrlResult, err
	} else if (ctrlResult != ctrl.Result{}) {
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.DeploymentReadyCondition,
			condition.RequestedReason,
			condition.SeverityInfo,
			condition.DeploymentReadyRunningMessage))
		return ctrlResult, nil
	}

	// OnDelete: if the network hash has changed, delete the outdated OVS pods
	// one at a time
	if ovsOnDelete && netHashChange {
		// Check if we have a deletion in progress
		inProgress, err := r.ovsDeleteInProgress(ctx, instance, isOutdatedPod)
		if err != nil {
			Log.Info(fmt.Sprintf("Error: %s", err))
		}
		if inProgress {
			// Wait until deletion has been finalized, to mimic
			// a rolling update
			return ctrl.Result{RequeueAfter: time.Second * 5}, nil
		}
		// Delete the next pod where the network hash is different from expected
		deleted, err := r.deleteOldOVSPods(ctx, instance, isOutdatedPod)
		if err != nil {
			return ctrl.Result{}, err
		}
		if deleted {
			return ctrl.Result{Requeue: true}, nil
		}
		// No outdated pod left and no deletion in progress: the new network
		// config is applied on every node, record it as the applied one
		instance.Status.Hash, _ = util.SetHash(instance.Status.Hash, ovnv1.OVSNetworkHash, networkHash)
		Log.Info(fmt.Sprintf("OVS network hash rollout finished - %s", networkHash))
	}

	instance.Status.OVSNumberReady = ovsdset.GetDaemonSet().Status.NumberReady

	// verify if network attachment matches expectations
	networkReady, networkAttachmentStatus, err := nad.VerifyNetworkStatusFromAnnotation(ctx, helper, networkAttachmentsNoPhysNet, ovsServiceLabels, instance.Status.OVSNumberReady)
	if err != nil {
		return ctrl.Result{}, err
	}

	instance.Status.NetworkAttachments = networkAttachmentStatus
	if !networkReady {
		err := fmt.Errorf("%w with ips as configured in NetworkAttachments: %s", util.ErrPodsInterfaces, instance.Spec.NetworkAttachment)
		instance.Status.Conditions.Set(condition.FalseCondition(
			condition.NetworkAttachmentsReadyCondition,
			condition.ErrorReason,
			condition.SeverityWarning,
			condition.NetworkAttachmentsReadyErrorMessage,
			err.Error()))

		return ctrl.Result{}, err
	}
	instance.Status.Conditions.MarkTrue(condition.NetworkAttachmentsReadyCondition, condition.NetworkAttachmentsReadyMessage)

	// create DaemonSet - end

	// Create metrics DaemonSet - start
	// Create metrics DaemonSet if metrics are enabled and exporter image is specified
	var metricsdset *daemonset.DaemonSet
	if instance.Spec.ExporterImage != "" && (instance.Spec.MetricsEnabled == nil || *instance.Spec.MetricsEnabled) {

		cmLabels := labels.GetLabels(instance, labels.GetGroupLabel(ovnv1.ServiceNameOVNController), map[string]string{})
		metricsConfigMap := ovncontroller.GetMetricsConfigMap(instance)
		metricsConfigMap.Labels = cmLabels
		metricsCms := []util.Template{metricsConfigMap}
		err = configmap.EnsureConfigMaps(ctx, helper, instance, metricsCms, &metricsConfigMapVars)
		if err != nil {
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.ServiceConfigReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.ServiceConfigReadyErrorMessage,
				err.Error()))
			return ctrl.Result{}, err
		}

		// Create metrics-specific hash from only metrics-relevant configurations
		metricsInputHash, err := r.createMetricsHashOfInputHashes(ctx, instance, metricsConfigMapVars)
		if err != nil {
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.ServiceConfigReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.ServiceConfigReadyErrorMessage,
				err.Error()))
			return ctrl.Result{}, err
		}

		metricsLabels := map[string]string{
			common.AppSelector: ovnv1.ServiceNameOVNControllerMetrics,
			"metrics":          "enabled",
		}

		// Define a new DaemonSet object for OVNController metrics using metrics-specific hash
		metricsdset = daemonset.NewDaemonSet(
			ovncontroller.CreateMetricsDaemonSet(instance, metricsInputHash, metricsLabels, topology),
			time.Duration(5)*time.Second,
		)

		ctrlResult, err = metricsdset.CreateOrPatch(ctx, helper)
		if err != nil {
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.DeploymentReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.DeploymentReadyErrorMessage,
				err.Error()))
			return ctrlResult, err
		} else if (ctrlResult != ctrl.Result{}) {
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.DeploymentReadyCondition,
				condition.RequestedReason,
				condition.SeverityInfo,
				condition.DeploymentReadyRunningMessage))
			return ctrlResult, nil
		}

		instance.Status.MetricsNumberReady = metricsdset.GetDaemonSet().Status.NumberReady

		// Create metrics service
		// Split to per pod service as part of https://issues.redhat.com/browse/OSPRH-3019
		serviceName := fmt.Sprintf("%s-metrics", ovnv1.ServiceNameOVNController)
		metricsService, err := service.NewService(
			ovncontroller.MetricsService(serviceName, instance, metricsLabels, metricsLabels),
			time.Duration(5)*time.Second,
			nil,
		)
		if err != nil {
			return ctrl.Result{}, err
		}

		ctrlResult, err = metricsService.CreateOrPatch(ctx, helper)
		if err != nil {
			instance.Status.Conditions.Set(condition.FalseCondition(
				condition.DeploymentReadyCondition,
				condition.ErrorReason,
				condition.SeverityWarning,
				condition.DeploymentReadyErrorMessage,
				err.Error()))
			return ctrlResult, err
		} else if (ctrlResult != ctrl.Result{}) {
			return ctrlResult, nil
		}
	} else {
		// Cleanup metrics DaemonSet
		metricsDsName := ovnv1.ServiceNameOVNControllerMetrics
		if err := r.deleteResourceIfExists(ctx, &appsv1.DaemonSet{}, metricsDsName, instance.Namespace); err != nil {
			Log.Error(err, "Failed to delete metrics DaemonSet")
			return ctrl.Result{}, err
		}

		// Cleanup metrics Service
		metricsServiceName := fmt.Sprintf("%s-metrics", ovnv1.ServiceNameOVNController)
		if err := r.deleteResourceIfExists(ctx, &corev1.Service{}, metricsServiceName, instance.Namespace); err != nil {
			Log.Error(err, "Failed to delete metrics Service")
			return ctrl.Result{}, err
		}

		// Cleanup metrics ConfigMap
		metricsConfigMapName := fmt.Sprintf("%s-metrics-config", instance.Name)
		if err := r.deleteResourceIfExists(ctx, &corev1.ConfigMap{}, metricsConfigMapName, instance.Namespace); err != nil {
			Log.Error(err, "Failed to delete metrics ConfigMap")
			return ctrl.Result{}, err
		}

		// Reset metrics status counter
		instance.Status.MetricsNumberReady = 0
	}
	// create metrics DaemonSet - end

	// Check if all DaemonSets are ready AND rollout complete
	ovnDSReady := r.isDaemonSetRolloutComplete(ctx, dset.GetDaemonSet(), false)
	ovsDSReady := r.isDaemonSetRolloutComplete(ctx, ovsdset.GetDaemonSet(), ovsOnDelete)
	if !ovsOnDelete && ovsDSReady {
		// RollingUpdate: Kubernetes finished rolling out the current pod
		// template, record its network config as the applied one (used if
		// the strategy is later switched to OnDelete)
		if hashMap, changed := util.SetHash(instance.Status.Hash, ovnv1.OVSNetworkHash, networkHash); changed {
			instance.Status.Hash = hashMap
			Log.Info(fmt.Sprintf("OVS network hash rollout finished - %s", networkHash))
		}
	}

	var metricsReady = true
	if metricsdset != nil {
		metricsReady = r.isDaemonSetRolloutComplete(ctx, metricsdset.GetDaemonSet(), false)
	}

	allReady := ovnDSReady && ovsDSReady && metricsReady

	if allReady {
		instance.Status.Conditions.MarkTrue(condition.DeploymentReadyCondition, condition.DeploymentReadyMessage)
	} else {
		// Log specific readiness states for debugging
		Log.Info("DaemonSet rollout in progress",
			"ovnReady", ovnDSReady,
			"ovsReady", ovsDSReady,
			"metricsReady", metricsReady)
		instance.Status.Conditions.MarkFalse(condition.DeploymentReadyCondition,
			condition.RequestedReason, condition.SeverityInfo,
			"DaemonSet rollout in progress")
	}

	sbCluster, err := ovnv1.GetDBClusterByType(ctx, helper, instance.Namespace, map[string]string{}, ovnv1.SBDBType)
	if err != nil {
		Log.Info("No SB OVNDBCluster defined. Exiting reconcile.")
		return ctrl.Result{}, nil
	}

	// create OVN Config Job - start
	// Waits for OVS pods to run the configJob which basically will set config into OVS database
	if instance.Status.OVSNumberReady != instance.Status.DesiredNumberScheduled {
		Log.Info("OVS DaemonSet not ready yet. Configuration job cannot be started.")
		return ctrl.Result{Requeue: true}, nil
	}
	jobsDef, err := ovncontroller.ConfigJob(ctx, r.Client, instance, sbCluster, ovnServiceLabels)
	if err != nil {
		Log.Error(err, "Failed to create OVN controller configuration Job")
		return ctrl.Result{}, err
	}
	for _, jobDef := range jobsDef {
		configHashKey := ovnv1.OVNConfigHash + "-" + jobDef.Spec.Template.Spec.NodeName
		configHash := instance.Status.Hash[configHashKey]
		configJob := job.NewJob(
			jobDef,
			configHashKey,
			false,
			time.Duration(5)*time.Second,
			configHash,
		)
		ctrlResult, err = configJob.DoJob(ctx, helper)
		if (ctrlResult != ctrl.Result{}) {
			instance.Status.Conditions.Set(
				condition.FalseCondition(
					condition.ServiceConfigReadyCondition,
					condition.RequestedReason,
					condition.SeverityInfo,
					condition.ServiceConfigReadyMessage,
				),
			)
			return ctrlResult, nil
		}
		if err != nil {
			Log.Error(err, "Failed to configure OVN controller")
			instance.Status.Conditions.Set(
				condition.FalseCondition(
					condition.ServiceConfigReadyCondition,
					condition.RequestedReason,
					condition.SeverityInfo,
					condition.ServiceConfigReadyErrorMessage,
					err.Error(),
				),
			)
			return ctrl.Result{}, err
		}
		if configJob.HasChanged() {
			instance.Status.Hash[configHashKey] = configJob.GetHash()
			Log.Info(fmt.Sprintf("Job %s hash added - %s", jobDef.Name, instance.Status.Hash[configHashKey]))
		}
	}
	instance.Status.Conditions.MarkTrue(condition.ServiceConfigReadyCondition, condition.ServiceConfigReadyMessage)
	// create OVN Config Job - end

	Log.Info("Reconciled Service successfully")

	return ctrl.Result{}, nil
}

// generateServiceConfigMaps - create configmaps which hold scripts and service configuration
func (r *OVNControllerReconciler) generateServiceConfigMaps(
	ctx context.Context,
	h *helper.Helper,
	instance *ovnv1.OVNController,
	envVars *map[string]env.Setter,
) error {
	// Create/update configmaps from templates
	cmLabels := labels.GetLabels(instance, labels.GetGroupLabel(ovnv1.ServiceNameOVNController), map[string]string{})

	templateParameters := make(map[string]any)
	if instance.Spec.NetworkAttachment != "" {
		templateParameters["OVNEncapNIC"] = nad.GetNetworkIFName(instance.Spec.NetworkAttachment)
	} else {
		templateParameters["OVNEncapNIC"] = "eth0"
	}
	cms := []util.Template{
		// ScriptsConfigMap
		{
			Name:          fmt.Sprintf("%s-scripts", instance.Name),
			Namespace:     instance.Namespace,
			Type:          util.TemplateTypeScripts,
			InstanceType:  instance.Kind,
			Labels:        cmLabels,
			ConfigOptions: templateParameters,
		},
	}

	// Create the main scripts configmap with envVars
	err := configmap.EnsureConfigMaps(ctx, h, instance, cms, envVars)
	if err != nil {
		return err
	}

	// Add additional ConfigMap for extra configuration scripts
	extraScriptsTemplateParameters := make(map[string]any)
	extraScriptsTemplateParameters["OVNEncapTos"] = instance.Spec.ExternalIDS.OvnEncapTos
	extraScriptsTemplateParameters["OVNRemoteProbeInterval"] = instance.Spec.ExternalIDS.OvnRemoteProbeInterval
	extraScriptsTemplateParameters["OVSLogLevel"] = instance.Spec.OVSLogLevel
	extraScriptsTemplateParameters["OVNLogLevel"] = instance.Spec.OVNLogLevel

	extraCms := []util.Template{
		{
			Name:      fmt.Sprintf("%s-extra-scripts", instance.Name),
			Namespace: instance.Namespace,
			Type:      util.TemplateTypeNone,
			AdditionalTemplate: map[string]string{
				"configure-ovn.sh": "/ovncontroller/config/configure-ovn.sh",
			},
			InstanceType:  instance.Kind,
			Labels:        cmLabels,
			ConfigOptions: extraScriptsTemplateParameters,
		},
	}

	// Create the extra scripts configmap without envVars (only used by config job)
	return configmap.EnsureConfigMaps(ctx, h, instance, extraCms, nil)
}

// createHashOfInputHashes - creates a hash of hashes which gets added to the resources which requires a restart
// if any of the input resources change, like configs, passwords, ...
//
// returns the hash, whether the hash changed (as a bool) and any error
func (r *OVNControllerReconciler) createHashOfInputHashes(
	ctx context.Context,
	instance *ovnv1.OVNController,
	envVars map[string]env.Setter,
	hashkey string,
) (string, bool, error) {
	Log := r.GetLogger(ctx)

	var hashMap map[string]string
	changed := false
	mergedMapVars := env.MergeEnvs([]corev1.EnvVar{}, envVars)
	hash, err := util.ObjectHash(mergedMapVars)
	if err != nil {
		return hash, changed, err
	}
	if hashMap, changed = util.SetHash(instance.Status.Hash, hashkey, hash); changed {
		instance.Status.Hash = hashMap
		Log.Info(fmt.Sprintf("Input maps hash %s - %s", hashkey, hash))
	}
	return hash, changed, nil
}

// createHashOfNetworkHashes - computes the hash of the OVS network config and
// decides whether the ovn-controller-ovs pods need to be replaced.
//
// The last applied hash is kept in Status.Hash[OVSNetworkHash]. It returns:
//   - networkHash: hash of the current network config
//   - changed: true if any ovn-controller-ovs pod must be replaced, because the
//     config differs from the applied one or because a pod still runs with a
//     different NETWORK_HASH (e.g. rollout interrupted by an operator restart)
//   - replaceMissingHash: true if pods without NETWORK_HASH (created before
//     this env var existed) must be considered outdated too. That's only the
//     case when the config differs from the applied one; otherwise those pods
//     already run the applied config and must be left alone.
//
// When no applied hash is stored yet (first reconcile after an operator
// update) the current hash is recorded as the baseline and no pod is replaced,
// so an operator update does not restart the OVS pods.
func (r *OVNControllerReconciler) createHashOfNetworkHashes(
	ctx context.Context,
	k8sClient client.Client,
	instance *ovnv1.OVNController,
	netVars map[string]any,
) (string, bool, bool, error) {
	Log := r.GetLogger(ctx)

	networkHash, err := util.ObjectHash(netVars)
	if err != nil {
		return networkHash, false, false, err
	}

	appliedHash, hasApplied := instance.Status.Hash[ovnv1.OVSNetworkHash]
	if !hasApplied {
		instance.Status.Hash, _ = util.SetHash(instance.Status.Hash, ovnv1.OVSNetworkHash, networkHash)
		Log.Info(fmt.Sprintf("No applied OVS network hash, recording baseline - %s", networkHash))
	}
	replaceMissingHash := hasApplied && appliedHash != networkHash
	if replaceMissingHash {
		Log.Info(fmt.Sprintf("OVS network config changed: %s (applied) - %s (new)", appliedHash, networkHash))
		return networkHash, true, true, nil
	}

	// Config matches the applied one, but pods with a different NETWORK_HASH
	// may still be around (rollout interrupted, or config reverted mid-rollout)
	podList, err := ovncontroller.GetOVSControllerPods(ctx, k8sClient, instance)
	if err != nil {
		return networkHash, false, false, err
	}
	for i := range podList.Items {
		ovsPod := &podList.Items[i]
		if podHash, found := getOVSPodNetworkHash(ovsPod); found && podHash != networkHash {
			Log.Info(fmt.Sprintf("Pod %s has an outdated network hash: %s (old) - %s (new)", ovsPod.Name, podHash, networkHash))
			return networkHash, true, false, nil
		}
	}

	return networkHash, false, false, nil
}

// getOVSPodNetworkHash - returns the NETWORK_HASH env value of an
// ovn-controller-ovs pod, and whether the pod has it at all
func getOVSPodNetworkHash(pod *corev1.Pod) (string, bool) {
	for _, container := range pod.Spec.Containers {
		for _, podEnv := range container.Env {
			if podEnv.Name == "NETWORK_HASH" {
				return podEnv.Value, true
			}
		}
	}
	return "", false
}

// isOVSPodNetworkOutdated - whether an ovn-controller-ovs pod runs a network
// config other than networkHash. Pods without NETWORK_HASH are only considered
// outdated when replaceMissingHash is set.
func isOVSPodNetworkOutdated(pod *corev1.Pod, networkHash string, replaceMissingHash bool) bool {
	podHash, found := getOVSPodNetworkHash(pod)
	if !found {
		return replaceMissingHash
	}
	return podHash != networkHash
}

// createMetricsHashOfInputHashes - creates a metrics-specific hash of hashes for the metrics daemonset
// This is separate from the main config hash to avoid unnecessary restarts when non-metrics configs change
func (r *OVNControllerReconciler) createMetricsHashOfInputHashes(
	ctx context.Context,
	instance *ovnv1.OVNController,
	envVars map[string]env.Setter,
) (string, error) {
	Log := r.GetLogger(ctx)

	mergedMapVars := env.MergeEnvs([]corev1.EnvVar{}, envVars)
	hash, err := util.ObjectHash(mergedMapVars)
	if err != nil {
		return hash, err
	}
	if hashMap, changed := util.SetHash(instance.Status.Hash, "MetricsInputHashName", hash); changed {
		instance.Status.Hash = hashMap
		Log.Info(fmt.Sprintf("Metrics input maps hash %s - %s", "MetricsInputHashName", hash))
	}
	return hash, nil
}

// OVSDeleteInProgress - Check if the update of the pods is still in progress
func (r *OVNControllerReconciler) ovsDeleteInProgress(
	ctx context.Context,
	instance *ovnv1.OVNController,
	isOutdated func(*corev1.Pod) bool,
) (bool, error) {
	Log := r.GetLogger(ctx)

	podList, err := ovncontroller.GetOVSControllerPods(ctx, r.Client, instance)
	if err != nil {
		Log.Info(fmt.Sprintf("Error: %s", err))
		return true, err
	}

	for i := range podList.Items {
		ovsPod := &podList.Items[i]
		if isOutdated(ovsPod) {
			// Pod still runs an old network config, check if it's terminating
			if !ovsPod.DeletionTimestamp.IsZero() {
				// Pod has deletionTimestamp it's scheduled for terminating
				return true, nil
			}
			continue
		}

		// Pods without NETWORK_HASH that are not being replaced are not part
		// of the rollout
		if _, found := getOVSPodNetworkHash(ovsPod); !found {
			continue
		}

		// This is a new pod with the current network config, check it's up and ready

		// Check that those structs are not nil, if are nil it means it hadn't been pick up yet by kubelet
		if ovsPod.Status.InitContainerStatuses == nil || ovsPod.Status.ContainerStatuses == nil {
			return true, nil
		}

		// Init containers needs to be Terminated and with exitCode 0
		for _, initContainerStatus := range ovsPod.Status.InitContainerStatuses {
			if initContainerStatus.State.Running != nil || initContainerStatus.State.Waiting != nil {
				// InitContainerStatus is either still running or being created
				return true, nil
			}
		}

		// Containers needs to be running
		for _, podStatus := range ovsPod.Status.ContainerStatuses {
			// Pod is not running yet or is running but not ready
			if podStatus.State.Running == nil || !podStatus.Ready {
				return true, nil
			}
		}
		// Check pod overall status
		if ovsPod.Status.Phase != corev1.PodRunning {
			return true, nil
		}
	}
	return false, nil
}

// deleteOldOVSPods - Deletes the first OVS pod running an outdated network
// config. Returns true if a pod was deleted, false if none is left.
func (r *OVNControllerReconciler) deleteOldOVSPods(
	ctx context.Context,
	instance *ovnv1.OVNController,
	isOutdated func(*corev1.Pod) bool,
) (bool, error) {
	Log := r.GetLogger(ctx)

	podList, err := ovncontroller.GetOVSControllerPods(ctx, r.Client, instance)
	if err != nil {
		Log.Info(fmt.Sprintf("Error: %s", err))
		return false, err
	}
	for i := range podList.Items {
		ovsPod := &podList.Items[i]
		if !isOutdated(ovsPod) {
			continue
		}
		Log.Info(fmt.Sprintf("Pod: %s has an outdated network hash, deleting pod", ovsPod.Name))
		if err := r.Delete(ctx, ovsPod); err != nil && !k8s_errors.IsNotFound(err) {
			Log.Info(fmt.Sprintf("ERROR %s", err))
			return false, err
		}
		return true, nil
	}

	return false, nil
}

// isDaemonSetRolloutComplete checks if a DaemonSet rollout is complete and all pods are ready
// onDelete: the DaemonSet uses the OnDelete update strategy, so pods running an
// older pod template are expected until the user deletes them.
func (r *OVNControllerReconciler) isDaemonSetRolloutComplete(ctx context.Context, ds appsv1.DaemonSet, onDelete bool) bool {
	Log := r.GetLogger(ctx)

	// Check if generation is observed (ensures we're looking at current spec)
	if ds.Status.ObservedGeneration < ds.Generation {
		return false
	}

	// If nothing is desired to be scheduled, consider rollout complete
	if ds.Status.DesiredNumberScheduled == 0 {
		return true
	}

	// Check if all pods are ready
	if ds.Status.NumberReady != ds.Status.DesiredNumberScheduled {
		return false
	}

	// CRITICAL: Check if all pods are updated to new version
	// Skipped with the OnDelete strategy: pods only get the new template
	// (e.g. a new image) when the user deletes them
	if ds.Status.UpdatedNumberScheduled != ds.Status.DesiredNumberScheduled {
		if !onDelete {
			return false
		}
		Log.Info(fmt.Sprintf("DaemonSet %s uses OnDelete and some pods run an older pod template, consider manually restarting them", ds.Name))
	}

	// Check if there are any unavailable pods
	if ds.Status.NumberUnavailable > 0 {
		return false
	}

	return true
}

// deleteResourceIfExists deletes a Kubernetes resource if it exists, ignoring NotFound errors
func (r *OVNControllerReconciler) deleteResourceIfExists(ctx context.Context, obj client.Object, name, namespace string) error {
	obj.SetName(name)
	obj.SetNamespace(namespace)

	err := r.Delete(ctx, obj)
	if err != nil && !k8s_errors.IsNotFound(err) {
		return err
	}
	return nil
}
