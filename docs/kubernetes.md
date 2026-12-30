# Legion on Kubernetes

Operational runbooks are in [`docs/kubernetes/`](kubernetes/), and each new topic adds only its own page there.

Start with the [Agent Sandbox runtime](kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md) to run Legion on Kubernetes.
Each migration carries its rollback SQL in its own header, or says that it carries none.
`legiond ways-back` runs the ways back of a rollback in one transaction; see [The ways back a rollback runs](kubernetes/the-ways-back-a-rollback-runs.md) for that command, the order and the manual route, and [Rollback files](rollbacks/README.md) for instructions that do not belong in a migration header.
