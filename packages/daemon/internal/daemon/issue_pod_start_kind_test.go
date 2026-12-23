package daemon

const issuePodStartLiveProject = "START"

var issuePodStartLiveIssues = [2]string{issuePodStartLiveProject + "-1", issuePodStartLiveProject + "-2"}

const issuePodStartLiveResources = `    resources:
      issue: {cpu: 4, cpu_request: 500m, memory: 12Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
    repository_cache:
      resources: {cpu: 2, cpu_request: 500m, memory: 4Gi, memory_request: 1Gi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
`
