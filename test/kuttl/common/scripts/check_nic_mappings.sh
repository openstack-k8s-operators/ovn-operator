#!/bin/bash
set -eu -o pipefail

# With no arguments, expect both keys to be absent after the last deletion.
# Otherwise check the expected physnet and the interfaces removed on replacement.
# Check mappings only on a settled rollout: all pods on the current template
# and none terminating. A terminating pod stays Ready through its preStop
# grace period, so a pod count alone can hold mid-rollout and the next test
# step would stack a new daemonset generation onto an unfinished rollout.
desired=$(oc get ds ovn-controller-ovs -n "$NAMESPACE" -o jsonpath='{.status.desiredNumberScheduled}')
updated=$(oc get ds ovn-controller-ovs -n "$NAMESPACE" -o jsonpath='{.status.updatedNumberScheduled}')
[[ $updated == "$desired" ]]
pods=$(oc get pods -n "$NAMESPACE" -l service=ovn-controller-ovs -o json |
    jq -er --argjson desired "$desired" '.items | select(length == $desired) |
        select(all(.[]; .metadata.deletionTimestamp == null)) |
        select((map(.spec.nodeName | select(length > 0)) | unique | length) == $desired) | .[].metadata.name')
declare -A seen
rsh() { oc rsh -n "$NAMESPACE" "$pod" "$@"; }
for pod in $pods; do
    echo "Checking NIC mappings on $pod"
    if [[ $# == 0 ]]; then
        mappings=$(rsh ovs-vsctl --if-exists get open . external_ids:ovn-bridge-mappings external_ids:ovn-chassis-mac-mappings)
        if [[ -n $mappings ]]; then
            echo "Unexpected mappings on $pod: $mappings" >&2
            exit 1
        fi
        continue
    fi

    rsh ip link show dev "$1"
    rsh ip link show dev "br-$1"
    rsh ovs-vsctl list-ports "br-$1" | grep -Fx "$1"
    for link in "$2" "br-$2"; do
        message=$(rsh ip link show dev "$link" 2>&1) && exit 1
        [[ $message == *'does not exist'* ]]
    done

    bridge=$(rsh ovs-vsctl get open . external_ids:ovn-bridge-mappings | tr -d '"')
    [[ $bridge == "$1:br-$1" ]]
    mapping=$(rsh ovs-vsctl get open . external_ids:ovn-chassis-mac-mappings | tr -d '"')
    mac=${mapping#*:}
    [[ $mapping == "$1:$mac" && $mac =~ ^[[:xdigit:]][26aAeE](:[[:xdigit:]]{2}){5}$ ]]
    if [[ -n ${seen[${mac,,}]:-} ]]; then
        echo "Duplicate chassis MAC $mac on $pod and ${seen[${mac,,}]}" >&2
        exit 1
    fi
    seen[${mac,,}]=$pod
done
