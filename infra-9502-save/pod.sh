#!/usr/bin/env bash
# pod.sh: functions of put.sh and get.sh: the claim i9502-pod-files and a small pod that mounts it. Nothing else is made or deleted.
NS=dispatch-scratch CLAIM=i9502-pod-files RUN=i9502-pod-files
k() { kubectl --context dispatch -n "$NS" "$@"; }

claim() { # the claim; it stays until somebody deletes it by hand
  k get pvc "$CLAIM" -o name >/dev/null 2>&1 && return 0
  jq -n --arg n "$CLAIM" --arg r "$RUN" '{apiVersion: "v1", kind: "PersistentVolumeClaim",
    metadata: {name: $n, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "files", "dispatch-loadtest/run": $r},
      annotations: {"dispatch-loadtest/issue": "INFRA-9502", "dispatch-loadtest/ends": "2027-01-31T12:00:00Z",
        "dispatch-loadtest/keep": "the working files of INFRA-9502, for the pod that follows ours; run/save/get.sh fetches them"}},
    spec: {accessModes: ["ReadWriteOnce"], storageClassName: "premium-rwo", resources: {requests: {storage: "20Gi"}}}}' | k create -f - -o name
}

pod_up() { # a pod that holds the claim for at most an hour; its name is in POD
  POD=$RUN-$(date -u +%H%M%S)
  jq -n --arg n "$POD" --arg r "$RUN" --arg c "$CLAIM" '{apiVersion: "v1", kind: "Pod",
    metadata: {name: $n, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "files", "dispatch-loadtest/run": $r}},
    spec: {restartPolicy: "Never", activeDeadlineSeconds: 3600, terminationGracePeriodSeconds: 5, automountServiceAccountToken: false,
      securityContext: {seccompProfile: {type: "RuntimeDefault"}},
      nodeSelector: {"cloud.google.com/compute-class": "loadtest"},
      tolerations: [{key: "cloud.google.com/compute-class", operator: "Equal", value: "loadtest", effect: "NoSchedule"}],
      containers: [{name: "files", image: "mirror.gcr.io/library/postgres@sha256:d010eedf02d9fddccef1645e12d6ea4154b2b412606e130bc2149740613fcbc0",
        command: ["bash", "-c", "trap exit TERM; while :; do sleep 5 & wait $!; done"],
        resources: {requests: {cpu: "500m", memory: "512Mi", "ephemeral-storage": "256Mi"}, limits: {cpu: "500m", memory: "512Mi", "ephemeral-storage": "256Mi"}},
        securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["NET_RAW"]}},
        volumeMounts: [{name: "keep", mountPath: "/keep"}]}],
      volumes: [{name: "keep", persistentVolumeClaim: {claimName: $c}}]}}' | k create -f - -o name ${DRY:+--dry-run=server} || return 1
  [ -z "${DRY:-}" ] || return 0
  trap 'pod_down' EXIT
  k wait --for=condition=Ready "pod/$POD" --timeout=900s
}

pod_down() { [ -z "${POD:-}" ] || k delete pod "$POD" --ignore-not-found --wait=false; POD=; }

in_pod() { k exec -i "$POD" -- bash -c "$1" files "${@:2}"; }
