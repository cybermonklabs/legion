# RBAC the daemon needs

This subsection is the retired TypeScript daemon's;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for the live Role [RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs).

For the daemon's Role (LEGION-25), the verbs this runtime uses on core/v1 in its namespace:

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| resource | verbs |
| :--- | :--- |
| `pods` | `get`, `list`, `create`, `delete` |
| `pods/log` | `get` |
| `persistentvolumeclaims` | `get`, `list`, `create`, `delete`, `patch` |
| `secrets` | `create`, `delete` |
| `events` | `list` |

No `get` or `list` on Secrets: either returns Secret data, and a list would hand the daemon every Secret in the namespace, `legion-<project>-providers` and its provider keys included, which the design says the daemon never holds.
The orphan sweep names each per-pod Secret from the pod it belongs to (they share the name) and deletes by name.

A 403 fails the spawn (or stop) naming the verb and resource, e.g. `create secrets/legion-…`.
