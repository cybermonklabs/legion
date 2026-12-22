# Legion on Kubernetes

Operational runbooks are in [`docs/kubernetes/`](kubernetes/), and each new topic adds only its own page there.

Start with the [Agent Sandbox runtime](kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md) to run Legion on Kubernetes.
Each migration carries its rollback SQL in its own header; see [The ways back a rollback runs](kubernetes/the-ways-back-a-rollback-runs.md) for the order and [Rollback files](rollbacks/README.md) for instructions that do not belong in a migration header.

To move the pods of a running project, see [Releasing a project's pods](kubernetes/releasing-a-projects-pods.md) and [Moving a project's pods to another cluster](kubernetes/moving-a-projects-pods-to-another-cluster.md).
Before rolling back a daemon that has released a project, see [Rolling back below the project release](rollbacks/20261221094715_project_release.md).
