# Legion on Kubernetes

Operational runbooks are in [`docs/kubernetes/`](kubernetes/), and each new topic adds only its own page there.

Start with the [Agent Sandbox runtime](kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md) to run Legion on Kubernetes.
See [A Lattice workspace](kubernetes/a-lattice-workspace.md) for the opt-in workspace backed by the Lattice server.
Each migration carries its rollback SQL in its own header; see [The ways back a rollback runs](kubernetes/the-ways-back-a-rollback-runs.md) for the order and [Rollback files](rollbacks/README.md) for instructions that do not belong in a migration header.
