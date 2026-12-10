# Cutting over an instance from tmux to pods

This subsection is the retired TypeScript daemon's, its configuration block included;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

Drain every tree while it is still on tmux, stop the daemon, choose a new `state_dir`, and start with `runtime: kubernetes`.
The state file intentionally holds the controller's tmux locator beside root and worker pod locators; the daemon routes them by process kind.

The Go daemon's cutover is the same drain and fresh `state_dir`;
its [Configuration](configuration.md#configuration) says where its rules differ.

```yaml
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:<digest>
    kubeconfig: /home/legion/.kube/config
    storage_class: gp2
    tree_volume: 20Gi
    scheduling:
      node_selector: { legion.dev/pool: legion }
      tolerations: [{ key: legion.dev/pool, operator: Equal, value: legion, effect: NoSchedule }]
      priority_class: legion
nats_urls: [nats://nats.internal.example.com:4222]
envoy_url: http://envoy-listener.internal.example.com:9020
envoy_token_file: /home/legion/.config/legion/cybermonklabs-legion/envoy-api-token
dispatch_url: https://dispatch.internal.example.com
daemon_url: http://<devbox VPC IP>:<daemon port>
bind: <devbox VPC IP>
worker_stream_port: <worker stream port>
```

The reverse, a project moved from pods onto one tmux host, keeps its store:
the Go tmux daemon takes over the Kubernetes daemon's claims once every pod of the project is gone and its `legion.yaml` sets `runtime.tmux.take_over: kubernetes` (docs/deployment.md, "Moving a project onto tmux").

**`--resume` keeps the same-agent invariant, and the table is what keeps it.**
The tmux runtime looks for the recorded session file on the daemon host, in the other folders of the same sessions directory and of the pane's own sessions directory too.
A session found nowhere is a session no store holds, whether or not `take_over` is set:
the claim starts a fresh agent, charged nothing, and the loss is posted on the issue and told to its architect and to the new agent in its own prompt, so a lost session is loud rather than silent.
Oh My Pi refuses too: measured on the pinned build (`omp --resume=<missing path> --mode rpc`), it prints `Error: Session "<path>" not found.` on stderr, writes no frame, and exits 1 (`main.ts` opens a resume by path with `throwIfMissing: true` and ends the process on that error, `exitForSessionResolutionError`).
Under Kubernetes there is no file to look for and no init container that looks for one:
every session is a row in the session database, and the pod's disk, which dies with the pod, never holds a transcript.
The role's own launcher makes the check instead, inside the pod and before it starts the child:
it looks the recorded session up in the table through the mounted URL file and names which of two things it met in one field of its start answer, `session`, rather than in prose.
A table that holds no such session (`gone`) is that session gone, and the daemon starts the fresh agent above.
A table that does not exist, or a store that does not answer (`store-unreachable`), is a deployment fault that says nothing about the session:
the claim keeps it, nothing is charged, the start is tried again every minute, and the issue and the controller are told at once and then hourly until the store answers.
Should a resume by its file reach Oh My Pi with its row gone anyway, Oh My Pi exits 1 with `Session "<path>" not found.` before it registers anything, so the pod's launch fails and is counted there.
Either way the respawn fails loudly rather than quietly starting a new agent under the old role token (see [Selecting the store](selecting-the-store.md#selecting-the-store)).
A claim can record a session and no file of it: every release from `legion-v18.0.1` up to, and not including, `legion-v20.5.0` cleared the file at each issue close and kept the session id (dispatch://INFRA-4108).
Such a claim on Oh My Pi is resumed by its id, and never started as a fresh agent while it records the session, because the daemon refuses the registration of any other session on it.
A claim on Claude Code forgets such a session instead, because no runtime looks a Claude Code transcript up by its id.
The tmux runtime resumes the newest file named `*_<id>.jsonl` one folder below the pane's sessions directory.
Under Kubernetes the daemon names the id to the role's launcher (`resumeSession` in the start frame).
The launcher reads the newest row of the table whose path ends in `_<id>.jsonl`, and starts Oh My Pi with `--resume=<that row's path>`, which also resumes a session whose recorded directory no longer exists.
A table that holds no such row is that session gone, and the claim forgets it and starts the fresh agent above in the same try.
Where the session is found, the claim records its file again at the agent's registration.
The daemon names an id only to a launcher whose hello said `resumesBySession`.
A launcher from before that member runs only in a pod made before the daemon's boot on this release, because the daemon API contract moved with it and the image probe holds every newer pod to it.
Through such a launcher the daemon names no session and no file, and the agent's own command carries `--resume=<session id>`, which Oh My Pi looks up in the table itself.
That launcher reads no row and tells the agent that its workspace was not recreated, so the daemon's own prompt for that launch says that the workspace may have been recreated since the session last ran.
Where that start does not register as the recorded session, because its process ends first or the registration deadline passes, the next try forgets the session, and neither that end nor the forget is charged.
Oh My Pi ends such a start with exit code 1 when no row holds the id, on both builds measured, `18.18.6-sami.20261117-013345` and `18.18.6-sami.20261119-162325` (dispatch://INFRA-4108/comment/c0824089-87ef-4e1b-80e2-016a08e4133f).
The second measured build and the pinned build (`18.18.6-sami.20261209-063202`) wait up to 35 s for another process to release its lease or for the lease to expire (`main.ts`'s `claimOpenedSession` and `sql-session-storage.ts`'s `SESSION_OPEN_CLAIM_WAIT_MS`).
If the session remains held, they exit with code 1, because the daemon sets `OMP_SESSION_EXCLUSIVE=1` on every Oh My Pi resume.
A row whose recorded directory is gone ends such a start with exit code 1 on the first measured build only.
In RPC mode the pinned build resumes the same row and id, uses the launch directory, and leaves the transcript at its recorded path (`SessionManager.#openWorkspace`, `main.ts`'s `keepSessionInPlace` and `switchToResumedProject`).
The issue and its architect are told, with the notice kind `session-forgotten`, that the pod's launcher could not look the session up and that Oh My Pi did not resume it by its id.
The controller is not told, as it is not told of a lost session.
No pod is replaced and nothing waits for one: a replacement deletes the pod's disk with the unpushed work of every role whose process has stopped, and a wait for the pod's update round has no end in a pod where no other role runs.
A process that an earlier release started for such a claim can still register after the boot as a new session, on that release's older plugin contract.
The daemon refuses it `409` as before, charges nothing for its end, and the next launch takes one of the ways above.

**On kind, let the node pull the image from GHCR by digest** (the package is public; a fresh node pulled the 377 MB image in about 10 s).
Do not `kind load docker-image` a digest-only reference:
kind imports it as an anonymous `docker.io/library/import-<date>` image, containerd then answers every pod's pull for that digest with `image "docker.io/library/import-…@sha256:…": not found`, and neither `crictl rmi` nor `ctr images rm` clears it — the cluster has to be recreated.
