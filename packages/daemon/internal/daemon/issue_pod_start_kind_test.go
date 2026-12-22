package daemon

// The issue-pod start live proof (scripts/e2e/issue-pod-start-kind.sh and
// issue-pod-start-small-kind.sh, whose driver is issue_pod_start_live_test.go, built with -tags
// e2e) writes its legion.yaml and builds its Sandbox runtime with what is here and in
// burstable_kind_test.go. They are untagged so `go test` holds them to the loader's and the
// runtime's current contracts on every run.

// issuePodStartLiveProject is the proof's project; its two issues are START-1 and START-2
// (issuePodStartLiveIssues).
const issuePodStartLiveProject = "START"

// issuePodStartLiveIssues are the proof's two issues, launched one after the other on one
// repository: the first, whose launch makes the repository cache and which the driver ends once
// that cache is Ready, and the second, whose start the proof measures.
var issuePodStartLiveIssues = [2]string{issuePodStartLiveProject + "-1", issuePodStartLiveProject + "-2"}

// issuePodStartLiveResources is the proof's runtime.kubernetes reservations, the same in its base
// arm and its head arm. The issue pod's CPU limit is 4, as OS Verify's issue pods have; its memory
// limit, 12Gi, leaves room for the tree the checkout writes, which gVisor counts as the pod's memory.
// The requests only place the pods: the two issue pods and the repository cache request 1.5 CPU and
// 5 GiB, which fit on the one node of a kind cluster on a GitHub-hosted runner (4 CPUs, 16 GiB)
// beside the control plane and Agent Sandbox's controller.
const issuePodStartLiveResources = `    resources:
      issue: {cpu: 4, cpu_request: 500m, memory: 12Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
    repository_cache:
      resources: {cpu: 2, cpu_request: 500m, memory: 4Gi, memory_request: 1Gi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
`
