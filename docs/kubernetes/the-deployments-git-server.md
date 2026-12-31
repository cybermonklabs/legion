# The deployment's git server

By default Legion names `https://github.com/<owner>/<name>` for clones and fetches, and Git trusts the system's certificate authorities.
In Kubernetes, an operator can supply Git routing and trust settings in the container's numbered Git environment without changing that stored origin.
Two keys of `legion.yaml` move the repositories' git transport to a server of the deployment's own:

```yaml
git_base_url: https://git.internal.example/mirror   # the repository is <base>/<owner>/<name>
git_ca_file: git-ca.pem                              # relative to legion.yaml's directory, made absolute at load
```

`git_base_url` must be an `https://` URL with a host, and must hold no user information, query, fragment or `=`, nor an `@` after its host, where a credential holding a `/` written as the user lands; trailing slashes are dropped.
`GIT_ALLOW_PROTOCOL=https` still bounds every provisioning git, so no other scheme reaches a clone.
`git_ca_file` is a PEM file of certificates alone, at most 1 MiB, the most a pod's launcher reads in one frame (`shimwire.MaxFrameBytes`), and the loader refuses it without `git_base_url`.
Text outside the blocks, such as a comment line, is allowed, but every `-----BEGIN` line must open a block that decodes, wherever it stands in the file.
A relative path is resolved against the directory of `legion.yaml` and made absolute against the daemon's working directory, as `state_dir` is, because provisioning's git runs in another directory.
The daemon reads it at boot, and a file it cannot read or parse refuses the boot, as `legion config check` does.
Under `runtime: kubernetes` every launch's start frame carries the bundle beside the role's system prompt, and a launch whose frame would pass that bound is refused before its pod is touched.
Neither key moves GitHub's REST or GraphQL APIs, which the daemon, `gh` and the leak guard's visibility read still call.

**Where the origin reaches.**
The daemon's own clones and fetches use it under `runtime: tmux`:
the shared clone and its fetch (`workspace.Request.Origin` in `packages/daemon/internal/workspace/config.go`, a `workspace.GitOrigin` of `origin.go`), and the fetch of a reviewer's recorded commits into the issue's object store (`ensureReviewObjects`, `packages/daemon/internal/daemon/outbox.go`).
So does an issue pod's `workspace-init` and each repository cache's pod.
The daemon tells both `LEGION_GIT_BASE_URL`.
Where a bundle is configured, it adds the bundle to their provisioning Secret and tells them its path in `LEGION_GIT_ORIGIN_CA_FILE` (`gitOriginEnvironment`, `packages/daemon/internal/runtime/sandbox/gitorigin.go`).
Where `git_base_url` is configured, every launch carries it as `LEGION_GIT_BASE_URL`.
Where `git_ca_file` is configured, every launch carries the bundle as the launch secret `LEGION_GIT_ORIGIN_CA`.
Each runtime writes that bundle as a file behind `LEGION_GIT_ORIGIN_CA_FILE`.
`runtime.tmux.pane_env`, `runtime.kubernetes.pod.env` and `provider_keys` may set neither the base URL nor the bundle's file pointer, even when no bundle is configured.
Each provision points the clone's `origin` remote at `<base>/<owner>/<name>`, an existing clone included.
It also keeps a copy of the bundle in the clone's git directory, and names that copy in the clone's own configuration as `http.<base>/.sslCAInfo`.
So each later fetch and push of the clone, a role's included, trusts the bundle for that base.
`gh` reads only remotes on GitHub to find which repository a command is about, so the clone also keeps a `github` remote at `https://github.com/<owner>/<name>`, marked as `gh`'s default, with no fetch refspec and left out of `git fetch --all` (`keepGitHubRemote`).
A `github` remote the clone already held stays as it was set.
A reviewer's role-init fetches the recorded review commits from the same origin and trusts the copy of the bundle the shared clone keeps;
it reads no workspace Git configuration for that fetch (`workspace.PreparePodCheckout`, `packages/daemon/internal/workspace/review_prepare.go`).
When `legion review-read diff` needs missing history, it uses the same origin and the current launch's certificate file.
If the launch has no file, the reader uses the copy in the shared clone.

**The bundle trusts one URL.**
git applies `http.<base>/.sslCAInfo` only to URLs under that scheme, host, port and path prefix, so a fetch or push to any other host keeps the system's trust.
That holds even for a host whose certificate the bundle's own authority signed.
No `GIT_SSL_CAINFO` or global setting carries the bundle.
The leak guard's read of a push's destination runs with no git configuration file and drops every inherited `GIT_CONFIG` entry, as before.
Where its environment names the base and the bundle, it adds the one pair `-c http.<base>/.sslCAInfo=<bundle>` to that read's command line (`Guard.destinationTips`, `packages/daemon/internal/leakguard/held.go`).
A malformed base, or a bundle with no base, refuses the push as a setup failure.
This is the deployment's defence and not a boundary against a role.
A role runs as the same user as its pod's other processes, sets the environment of every git it starts, and can rewrite its clone's configuration.
The setting's narrower guarantee is that the bundle is named for the configured base alone, by the daemon's configuration, and never for GitHub or another host by it.

**Changing the setting.**
A clone records the base it was last set for in `.git/legion-origin`.
At its next provision a clone set for another base, or for none, loses that base's `http.<base>/.sslCAInfo` key and the copy of the bundle, and nothing else of its configuration.
Where the setting is gone, its `origin` points at GitHub again, and the `github` remote the setting added is removed, recorded as the setting's own in `.git/legion-origin-github`.
An issue pod's `workspace-init` runs once, when the pod starts, so a pod built before the setting changed keeps the clone configuration it was built with; the next pod of the issue provisions under the new setting.
A repository cache's pod is made again on the same Sandbox and volume when the base is set, changed or removed, or a bundle is added or removed, once it sends no tar (`templateReoriginated`, `packages/daemon/internal/runtime/sandbox/gitorigin.go`).
A renewed bundle's bytes alone reach the cache pod through its Secret, which the daemon updates as it updates the token, and the pod is kept.
While the cache pod waits to be made again, its Secret keeps a removed bundle its pod template still names, so the pod and any pod made again from that template can mount it.
