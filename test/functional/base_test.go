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

package functional_test

import (
	"encoding/json"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //revive:disable:dot-imports
	. "github.com/onsi/gomega"    //revive:disable:dot-imports
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	networkv1 "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	infranetworkv1 "github.com/openstack-k8s-operators/infra-operator/apis/network/v1beta1"
	condition "github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/tls"
	ovnv1 "github.com/openstack-k8s-operators/ovn-operator/api/v1beta1"
)

const (
	timeout  = time.Second * 45
	interval = timeout / 100
)

func GetDefaultOVNNorthdSpec() ovnv1.OVNNorthdSpec {
	return ovnv1.OVNNorthdSpec{
		OVNNorthdSpecCore: ovnv1.OVNNorthdSpecCore{},
	}
}

func GetTLSOVNNorthdSpec() ovnv1.OVNNorthdSpec {
	spec := GetDefaultOVNNorthdSpec()
	spec.TLS = tls.SimpleService{
		Ca: tls.Ca{
			CaBundleSecretName: CABundleSecretName,
		},
		GenericService: tls.GenericService{
			SecretName: ptr.To(OvnDbCertSecretName),
		},
	}
	return spec
}

func GetOVNNorthd(name types.NamespacedName) *ovnv1.OVNNorthd {
	return ovn.GetOVNNorthd(name)
}

func OVNNorthdConditionGetter(name types.NamespacedName) condition.Conditions {
	instance := ovn.GetOVNNorthd(name)
	return instance.Status.Conditions
}

func GetDefaultOVNDBClusterSpec() ovnv1.OVNDBClusterSpec {
	return ovnv1.OVNDBClusterSpec{
		OVNDBClusterSpecCore: ovnv1.OVNDBClusterSpecCore{
			DBType:         ovnv1.NBDBType,
			StorageRequest: "1G",
			StorageClass:   "local-storage",
		},
	}
}

func GetTLSOVNDBClusterSpec() ovnv1.OVNDBClusterSpec {
	spec := GetDefaultOVNDBClusterSpec()
	spec.TLS = tls.SimpleService{
		Ca: tls.Ca{
			CaBundleSecretName: CABundleSecretName,
		},
		GenericService: tls.GenericService{
			SecretName: ptr.To(OvnDbCertSecretName),
		},
	}
	return spec
}

func CreateOVNDBCluster(namespace string, spec ovnv1.OVNDBClusterSpec) client.Object {
	name := ovn.CreateOVNDBCluster(nil, namespace, spec)
	return ovn.GetOVNDBCluster(name)
}

func OVNDBClusterConditionGetter(name types.NamespacedName) condition.Conditions {
	instance := ovn.GetOVNDBCluster(name)
	return instance.Status.Conditions
}

func ScaleDBCluster(name types.NamespacedName, replicas int32) {
	Eventually(func(g Gomega) {
		c := ovn.GetOVNDBCluster(name)
		*c.Spec.Replicas = replicas
		g.Expect(k8sClient.Update(ctx, c)).Should(Succeed())
	}).Should(Succeed())
}

// CreateOVNDBClusters Creates NB and SB OVNDBClusters
func CreateOVNDBClusters(namespace string, nad map[string][]string, replicas int32) []types.NamespacedName {
	dbs := []types.NamespacedName{}
	for _, db := range []string{ovnv1.NBDBType, ovnv1.SBDBType} {
		spec := GetDefaultOVNDBClusterSpec()
		stringNad := ""
		// OVNDBCluster doesn't allow multiple NADs, hence map len
		// must be <= 1
		Expect(len(nad)).Should(BeNumerically("<=", 1))
		for k := range nad {
			if strings.Contains(k, "/") {
				// k = namespace/nad_name, split[1] will return nad_name (e.g. internalapi)
				stringNad = strings.Split(k, "/")[1]
			}
		}
		if len(nad) != 0 {
			// nad format needs to be map[string][]string{namespace + "/" + nad_name: ...} or empty
			Expect(stringNad).ToNot(Equal(""))
		}
		spec.DBType = db
		spec.NetworkAttachment = stringNad
		spec.Replicas = &replicas

		instance := CreateOVNDBCluster(namespace, spec)
		instanceName := types.NamespacedName{Name: instance.GetName(), Namespace: instance.GetNamespace()}

		dbName := "nb"
		if db == ovnv1.SBDBType {
			dbName = "sb"
		}
		statefulSetName := types.NamespacedName{
			Namespace: instance.GetNamespace(),
			Name:      "ovsdbserver-" + dbName,
		}
		th.SimulateStatefulSetReplicaReadyWithPods(
			statefulSetName,
			nad,
		)
		// Ensure that PODs are ready and DBCluster have been reconciled
		// with all information (Status.DBAddress and internalDBAddress
		// are set at the end of the reconcileService)
		Eventually(func(g Gomega) {
			ovndbcluster := ovn.GetOVNDBCluster(instanceName)
			endpoint := ""
			// Check External endpoint when NAD is set
			if len(nad) == 0 {
				endpoint, _ = ovndbcluster.GetInternalEndpoint()
			} else {
				endpoint, _ = ovndbcluster.GetExternalEndpoint()
			}
			g.Expect(endpoint).ToNot(BeEmpty())
		}, timeout, interval).Should(Succeed())

		dbs = append(dbs, instanceName)

	}

	logger.Info("OVNDBClusters created", "OVNDBCluster", dbs)
	return dbs
}

// DeleteOVNDBClusters Delete OVN DBClusters
func DeleteOVNDBClusters(names []types.NamespacedName) {
	for _, db := range names {
		th.DeleteInstance(ovn.GetOVNDBCluster(db))
	}
}

// GetOVNDBCluster Get OVNDBCluster
func GetOVNDBCluster(name types.NamespacedName) *ovnv1.OVNDBCluster {
	return ovn.GetOVNDBCluster(name)
}

// GetDaemonSet -
func GetDaemonSet(name types.NamespacedName) *appsv1.DaemonSet {
	ds := &appsv1.DaemonSet{}
	Eventually(func(g Gomega) {
		g.Expect(k8sClient.Get(ctx, name, ds)).Should(Succeed())
	}, timeout, interval).Should(Succeed())
	return ds
}

// ListDaemonsets -
func ListDaemonsets(namespace string) *appsv1.DaemonSetList {
	dss := &appsv1.DaemonSetList{}
	Expect(k8sClient.List(ctx, dss, client.InNamespace(namespace))).Should(Succeed())
	return dss
}

// SimulateDaemonsetNumberReady -
func SimulateDaemonsetNumberReady(name types.NamespacedName) {
	Eventually(func(g Gomega) {
		ds := GetDaemonSet(name)
		ds.Status.ObservedGeneration = ds.Generation
		ds.Status.NumberReady = 1
		ds.Status.DesiredNumberScheduled = 1
		ds.Status.UpdatedNumberScheduled = 1
		g.Expect(k8sClient.Status().Update(ctx, ds)).To(Succeed())

	}, timeout, interval).Should(Succeed())
	logger.Info("Simulated daemonset success", "on", name)
}

func GetDefaultOVNControllerSpec() ovnv1.OVNControllerSpec {
	return ovnv1.OVNControllerSpec{}
}

func GetTLSOVNControllerSpec() ovnv1.OVNControllerSpec {
	spec := GetDefaultOVNControllerSpec()
	spec.TLS = tls.SimpleService{
		Ca: tls.Ca{
			CaBundleSecretName: CABundleSecretName,
		},
		GenericService: tls.GenericService{
			SecretName: ptr.To(OvnDbCertSecretName),
		},
	}
	return spec
}

func CreateOVNController(namespace string, spec ovnv1.OVNControllerSpec) client.Object {

	name := ovn.CreateOVNController(nil, namespace, spec)
	return ovn.GetOVNController(name)
}

func DeleteOVNController(instance types.NamespacedName) {
	th.DeleteInstance(ovn.GetOVNController(instance))
}

func GetOVNController(name types.NamespacedName) *ovnv1.OVNController {
	return ovn.GetOVNController(name)
}

func OVNControllerConditionGetter(name types.NamespacedName) condition.Conditions {
	instance := ovn.GetOVNController(name)
	return instance.Status.Conditions
}

func SimulateDaemonsetNumberReadyWithPods(name types.NamespacedName, networkIPs map[string][]string) {
	ds := GetDaemonSet(name)

	for range int(1) {
		pod := &corev1.Pod{
			ObjectMeta: ds.Spec.Template.ObjectMeta,
			Spec:       ds.Spec.Template.Spec,
		}
		pod.Namespace = name.Namespace
		pod.Name = name.Name
		pod.Labels = map[string]string{
			"service": name.Name,
		}

		// NodeName required for getOVNControllerPods
		pod.Spec.NodeName = name.Name

		// If networkIPs is empty, skip adding network status annotations
		if len(networkIPs) > 0 {
			var netStatus []networkv1.NetworkStatus
			for network, IPs := range networkIPs {
				netStatus = append(
					netStatus,
					networkv1.NetworkStatus{
						Name: network,
						IPs:  IPs,
					},
				)
			}
			netStatusAnnotation, err := json.Marshal(netStatus)
			Expect(err).NotTo(HaveOccurred())
			pod.Annotations[networkv1.NetworkStatusAnnot] = string(netStatusAnnotation)
		}

		Expect(k8sClient.Create(ctx, pod)).Should(Succeed())
	}

	Eventually(func(g Gomega) {
		ds := GetDaemonSet(name)
		ds.Status.ObservedGeneration = ds.Generation
		ds.Status.NumberReady = 1
		ds.Status.DesiredNumberScheduled = 1
		ds.Status.UpdatedNumberScheduled = 1
		g.Expect(k8sClient.Status().Update(ctx, ds)).To(Succeed())

	}, timeout, interval).Should(Succeed())

	logger.Info("Simulated daemonset success", "on", name)
}

func CreateNAD(name types.NamespacedName) *networkv1.NetworkAttachmentDefinition {
	nad := &networkv1.NetworkAttachmentDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name.Name,
			Namespace: name.Namespace,
		},
		Spec: networkv1.NetworkAttachmentDefinitionSpec{
			Config: "",
		},
	}
	Eventually(func(g Gomega) {
		g.Expect(k8sClient.Create(ctx, nad)).Should(Succeed())
	}).Should(Succeed())

	return nad
}

func GetNAD(name types.NamespacedName) *networkv1.NetworkAttachmentDefinition {
	nad := &networkv1.NetworkAttachmentDefinition{}
	Eventually(func(g Gomega) {
		g.Expect(k8sClient.Get(ctx, name, nad)).Should(Succeed())
	}).Should(Succeed())

	return nad
}

func GetDNSData(name types.NamespacedName) *infranetworkv1.DNSData {
	dns := &infranetworkv1.DNSData{}
	Eventually(func(g Gomega) {
		g.Expect(k8sClient.Get(ctx, name, dns)).Should(Succeed())
	}).Should(Succeed())

	return dns
}

func GetDNSDataHostsList(namespace string, dnsEntryName string) []infranetworkv1.DNSHost {
	dnsEntry := GetDNSData(types.NamespacedName{Name: dnsEntryName, Namespace: namespace})

	return dnsEntry.Spec.Hosts
}

func CheckDNSDataContainsIP(namespace string, dnsEntryName string, ip string) bool {
	hostList := GetDNSDataHostsList(namespace, dnsEntryName)
	for _, host := range hostList {
		if host.IP == ip {
			return true
		}
	}
	return false
}

func GetPod(name types.NamespacedName) *corev1.Pod {
	pod := &corev1.Pod{}
	Eventually(func(g Gomega) {
		g.Expect(k8sClient.Get(ctx, name, pod)).Should(Succeed())
	}).Should(Succeed())

	return pod
}

func UpdatePod(pod *corev1.Pod) {
	Expect(k8sClient.Update(ctx, pod)).Should(Succeed())
}

func GetServicesListWithLabel(namespace string, labelSelectorMap ...map[string]string) *corev1.ServiceList {
	serviceList := &corev1.ServiceList{}
	serviceListOpts := client.ListOptions{
		Namespace: namespace,
	}
	if len(labelSelectorMap) > 0 {
		for i := range labelSelectorMap {
			for key, value := range labelSelectorMap[i] {
				ml := client.MatchingLabels{
					key: value,
				}
				ml.ApplyToList(&serviceListOpts)
			}
		}
	}
	Eventually(func(g Gomega) {
		g.Expect(k8sClient.List(ctx, serviceList, &serviceListOpts)).Should(Succeed())
	}).Should(Succeed())

	return serviceList
}

func expectPrivilegedDaemonSetPodSecurityContext(podSecurityContext *corev1.PodSecurityContext) {
	Expect(podSecurityContext).NotTo(BeNil())
	Expect(podSecurityContext.SeccompProfile).NotTo(BeNil())
	Expect(podSecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
}

func expectPrivilegedHostPathSecurityContext(
	securityContext *corev1.SecurityContext,
	withOVSCapabilities bool,
) {
	Expect(securityContext).NotTo(BeNil())
	Expect(securityContext.AllowPrivilegeEscalation).NotTo(BeNil())
	Expect(*securityContext.AllowPrivilegeEscalation).To(BeTrue())
	Expect(securityContext.ReadOnlyRootFilesystem).NotTo(BeNil())
	Expect(*securityContext.ReadOnlyRootFilesystem).To(BeFalse())
	Expect(securityContext.Privileged).NotTo(BeNil())
	Expect(*securityContext.Privileged).To(BeTrue())
	Expect(securityContext.RunAsUser).NotTo(BeNil())
	Expect(*securityContext.RunAsUser).To(Equal(int64(0)))
	Expect(securityContext.SeccompProfile).NotTo(BeNil())
	Expect(securityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))

	if withOVSCapabilities {
		Expect(securityContext.Capabilities).NotTo(BeNil())
		Expect(securityContext.Capabilities.Add).To(ContainElements(
			corev1.Capability("NET_ADMIN"),
			corev1.Capability("SYS_ADMIN"),
			corev1.Capability("SYS_NICE"),
		))
	} else {
		Expect(securityContext.Capabilities).To(BeNil())
	}
}

func expectLegacyOVSDaemonSetPodSecurityContext(podSecurityContext *corev1.PodSecurityContext) {
	if podSecurityContext == nil {
		return
	}
	Expect(podSecurityContext.SeccompProfile).To(BeNil())
}

func expectLegacyOVSHostPathSecurityContext(
	securityContext *corev1.SecurityContext,
	withOVSCapabilities bool,
) {
	Expect(securityContext).NotTo(BeNil())
	Expect(securityContext.Privileged).NotTo(BeNil())
	Expect(*securityContext.Privileged).To(BeTrue())
	Expect(securityContext.RunAsUser).NotTo(BeNil())
	Expect(*securityContext.RunAsUser).To(Equal(int64(0)))
	Expect(securityContext.AllowPrivilegeEscalation).To(BeNil())
	Expect(securityContext.ReadOnlyRootFilesystem).To(BeNil())
	Expect(securityContext.SeccompProfile).To(BeNil())

	if withOVSCapabilities {
		Expect(securityContext.Capabilities).NotTo(BeNil())
		Expect(securityContext.Capabilities.Add).To(ContainElements(
			corev1.Capability("NET_ADMIN"),
			corev1.Capability("SYS_ADMIN"),
			corev1.Capability("SYS_NICE"),
		))
	}
}

// Topology functions

// GetSampleDaemonSetTopologySpec - A sample (and opinionated) Topology Spec used to
// test OVN components
func GetSampleDaemonSetTopologySpec(selector string) map[string]any {
	// Build the topology Spec
	topologySpec := map[string]any{
		"affinity": map[string]any{
			"nodeAffinity": map[string]any{
				"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{
					"nodeSelectorTerms": []map[string]any{
						{
							"matchExpressions": []map[string]any{
								{
									"key":      "service",
									"operator": "In",
									"values": []string{
										selector,
									},
								},
							},
						},
					},
				},
			},
		},
	}
	return topologySpec
}

// GetSampleTopologySpec - A sample (and opinionated) Topology Spec used to
// test OVN components
func GetSampleTopologySpec(label string) (map[string]any, []corev1.TopologySpreadConstraint) {
	// Build the topology Spec
	topologySpec := map[string]any{
		"topologySpreadConstraints": []map[string]any{
			{
				"maxSkew":           1,
				"topologyKey":       corev1.LabelHostname,
				"whenUnsatisfiable": "ScheduleAnyway",
				"labelSelector": map[string]any{
					"matchLabels": map[string]any{
						"service": label,
					},
				},
			},
		},
	}
	// Build the topologyObj representation
	topologySpecObj := []corev1.TopologySpreadConstraint{
		{
			MaxSkew:           1,
			TopologyKey:       corev1.LabelHostname,
			WhenUnsatisfiable: corev1.ScheduleAnyway,
			LabelSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"service": label,
				},
			},
		},
	}
	return topologySpec, topologySpecObj
}

// GetDaemonSetNetworkHash - returns the NETWORK_HASH env value set in the
// first container of a daemonset template ("" if not set)
func GetDaemonSetNetworkHash(name types.NamespacedName) string {
	ds := GetDaemonSet(name)
	for _, e := range ds.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "NETWORK_HASH" {
			return e.Value
		}
	}
	return ""
}

// CreateOVSPodWithNetworkHash - creates a running and ready pod from the
// ovn-controller-ovs daemonset template on node podName. If networkHash is nil
// the NETWORK_HASH env var is removed (pod created by an operator version that
// didn't set it), otherwise it's set to *networkHash.
func CreateOVSPodWithNetworkHash(dsName types.NamespacedName, podName string, networkHash *string) types.NamespacedName {
	ds := GetDaemonSet(dsName)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        podName,
			Namespace:   dsName.Namespace,
			Labels:      map[string]string{"service": dsName.Name},
			Annotations: map[string]string{},
		},
		Spec: *ds.Spec.Template.Spec.DeepCopy(),
	}
	pod.Spec.NodeName = podName
	for i := range pod.Spec.Containers {
		env := []corev1.EnvVar{}
		for _, e := range pod.Spec.Containers[i].Env {
			if e.Name == "NETWORK_HASH" {
				if networkHash == nil {
					continue
				}
				e.Value = *networkHash
			}
			env = append(env, e)
		}
		pod.Spec.Containers[i].Env = env
	}
	Expect(k8sClient.Create(ctx, pod)).Should(Succeed())

	// Simulate kubelet: init containers completed, containers running and ready
	pod.Status.Phase = corev1.PodRunning
	for _, c := range pod.Spec.InitContainers {
		pod.Status.InitContainerStatuses = append(pod.Status.InitContainerStatuses, corev1.ContainerStatus{
			Name:  c.Name,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
		})
	}
	if pod.Status.InitContainerStatuses == nil {
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{}
	}
	for _, c := range pod.Spec.Containers {
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
			Name:  c.Name,
			Ready: true,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		})
	}
	Expect(k8sClient.Status().Update(ctx, pod)).Should(Succeed())

	name := types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}
	DeferCleanup(ForceDeletePod, name)
	return name
}

// IsPodDeleted - true if the pod is gone or marked for deletion. There is no
// kubelet in envtest, so a deleted pod bound to a node stays terminating.
func IsPodDeleted(name types.NamespacedName) bool {
	pod := &corev1.Pod{}
	err := k8sClient.Get(ctx, name, pod)
	if k8s_errors.IsNotFound(err) {
		return true
	}
	Expect(err).ToNot(HaveOccurred())
	return !pod.DeletionTimestamp.IsZero()
}

// ForceDeletePod - removes a pod immediately (what kubelet does once the pod
// is terminated)
func ForceDeletePod(name types.NamespacedName) {
	pod := &corev1.Pod{}
	pod.Name = name.Name
	pod.Namespace = name.Namespace
	err := k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0))
	if err != nil && !k8s_errors.IsNotFound(err) {
		Expect(err).ToNot(HaveOccurred())
	}
}

// TriggerDaemonSetStatusChange - bumps the daemonset status so the owner
// controller reconciles (pods aren't watched, kube's daemonset controller
// would update the status on pod changes)
func TriggerDaemonSetStatusChange(name types.NamespacedName) {
	Eventually(func(g Gomega) {
		ds := GetDaemonSet(name)
		ds.Status.ObservedGeneration = ds.Generation
		ds.Status.NumberAvailable++
		g.Expect(k8sClient.Status().Update(ctx, ds)).To(Succeed())
	}, timeout, interval).Should(Succeed())
}
