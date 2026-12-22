# Kubernetes API failure fixtures

These files contain Kubernetes `v1.Status` bodies. Capture verbose output into a private temporary file and extract only the response body. Do not copy request headers into the fixtures.

| Fixture | Capture or constructor |
| --- | --- |
| `forbidden.json` | `kubectl get --raw /api/v1/namespaces/legion/secrets -v=8` as the pod's own account. The message replaces the account name with `<service-account>`. |
| `not-found.json` | `kubectl get --raw /api/v1/namespaces/legion/pods/no-such-pod-p1c-qprcvr -v=8` as the pod's own account. |
| `expired.json` | `kubectl get --raw '/api/v1/namespaces/legion/pods?watch=1&resourceVersion=1&timeoutSeconds=5'` as the pod's own account. The fixture is the `object` of the first `ERROR` event. |
| `already-exists.json` | A build Job submitted through `KUBECONFIG=<manager-kubeconfig> kubectl create --dry-run=server -o json -v=8 -f <existing-job.json>` received `422 Invalid` from the resource-request admission policy before the check for an existing name. This fixture is from `apierrors.NewAlreadyExists`. |
| `invalid.json` | `KUBECONFIG=<manager-kubeconfig> kubectl create --dry-run=server -o json -v=8 -f <invalid-job.json>` with `spec.parallelism: -1` returned `422 Invalid`. |
| `too-many-requests.json` | `apierrors.NewTooManyRequests`. A read-only call cannot make API priority and fairness reject it on demand. |
| `internal-error.json` | `apierrors.NewInternalError`. A read-only call cannot make the API server fail internally on demand. |
| `service-unavailable.json` | `apierrors.NewServiceUnavailable`. A read-only call cannot make the API service unavailable on demand. |
| `timeout.json` | `apierrors.NewTimeoutError`. A read-only call cannot make the API server answer a timeout on demand. |
