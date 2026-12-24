# The pod-local metadata endpoint

Under Workload Identity a pod gets its Google credential from GKE's metadata server on its node.
Set `microvm.metadata` when a microVM pod does not reach that server.
Each microVM pod's launcher then serves, inside the pod, the paths of that server a Google client reads for the pod's own account (`packages/daemon/internal/launcher/metadata.go`): each microVM issue pod's, and the controller's pod's where `type` is `microvm`.
It gets the access token it hands out the way GKE's server does: it exchanges a projected Kubernetes ServiceAccount token at Google's Security Token Service.
A gVisor pod, and a microVM pod without the block, get none of it.

The block requires two keys:

- `workload_pool` is the cluster's Workload Identity pool, `<PROJECT_ID>.svc.id.goog`.

- `identity_provider` is the cluster's identity provider, `https://container.googleapis.com/v1/projects/<PROJECT_ID>/locations/<LOCATION>/clusters/<CLUSTER>`.

Optional `service_account` is the email of the one Google service account the launcher may impersonate.
Its IAM policy must allow the pod's workload identity to mint access tokens.
The launcher passes the same projected token to Security Token Service first, then uses the federated credential at IAM Credentials to mint the selected account's access token.
It exposes only the minted token; a refused mint does not expose the federated credential.

With the block the daemon adds two things to each microVM pod, an issue pod or the controller's (`workloadIdentityVolumes`, `manifest.go`, and the `launcherContainer` of `issuePod` and of `controllerPod`, `podkind.go`):

- a projected ServiceAccount token volume, `workload-identity-token`, for the audience `workload_pool`, with `expirationSeconds: 3600` and mode 0440, mounted read-only in a directory where the token is the file `token`.
  An issue pod mounts it at `/var/run/legion/roles/workload-identity` (`WorkloadIdentityDir`, `names.go`).
  That directory is under `/var/run/legion/roles`, which every role's namespace covers, so no role's process reads the token.
  In the controller's single-role form the pod mounts it at `/var/run/legion/workload-identity` (`ControllerWorkloadIdentityDir`, `names.go`), its launcher reads the token at `/var/run/legion/workload-identity/token`, and the controller's agent can read the token too.
  Where `session_database.writer_audience` is set, the launcher runs the roles-dir form and the pod mounts it at `/var/run/legion/roles/workload-identity`, where no role's namespace shows it.
  In the single-role form, the controller can also exchange the projection directly.
  Do not grant that federated principal access you intend to reserve for another workload.
  The kubelet writes a fresh token before the old one expires, and the launcher reads the file again at each exchange.

- the launcher flags `--metadata-workload-pool <workload_pool> --metadata-identity-provider <identity_provider>`, beside `--microvm`.
  With `service_account`, the launcher also receives `--metadata-service-account <service_account>`.
  A controller with a different Kubernetes ServiceAccount keeps the federated token route and does not receive the account flag.
  A Cloud SQL session store must set a separate `writer_audience` when `service_account` is set;
  the session writer does not use the worker's metadata credential.

Before it starts any role's generation, the controller's included, the launcher listens at `127.0.0.1:8169`.
That is the pod's loopback, which every role of an issue pod shares, since a role has no network namespace of its own.
Once it listens, the launcher sets `GCE_METADATA_HOST`, `GCE_METADATA_IP`, and `GCE_METADATA_ROOT` in its own environment and every role's environment.
The Cloud SDK uses `GCE_METADATA_ROOT` to detect the endpoint; Google auth libraries use HOST or IP.

For Cloud SDK discovery, set `LEGION_METADATA_PROJECT_NUMBER` in `runtime.kubernetes.pod.env` to the cluster project's numeric ID.
Supply `LEGION_METADATA_INSTANCE_ID` or `LEGION_METADATA_INSTANCE_ZONE` only where the deployment knows the actual instance values (the full `projects/<number>/zones/<zone>` for zone).
The launcher leaves an endpoint absent rather than substituting a cluster location or a pod identifier.
Do not set the three `GCE_METADATA_*` overrides in `runtime.kubernetes.pod.env` while the endpoint is on; the launcher sets them to its own listener.
A launcher that serves no endpoint leaves each generation's environment as it is.

The endpoint answers each path below as GKE's server answered it from a Legion issue pod:
the status, the `Metadata-Flavor: Google` header where GKE's carries it, the `Content-Type` (`application/text`, or `application/json` for a JSON body), the `Location` of a 301, and the body.
`packages/daemon/internal/launcher/testdata/gke-metadata.json` holds that recording, and the endpoint's tests compare its answers with it.
`<pool>` is `workload_pool`.
`<email>` is `service_account` when set, or `<pool>` otherwise.
`<account>` is `default` or `<email>`.
Each path below that does not start with `/` is under `/computeMetadata/v1/`:

- `/` answers `computeMetadata/`, and `/computeMetadata/` answers `v1/`, to any request.

- `/computeMetadata/v1/` itself lists `instance/`, `project/` and `universe/`.

- `project/` lists `project-id`, and `project/project-id` answers `<pool>` without `.svc.id.goog`.
  `numeric-project-id` is listed and served when the deployment supplies the numeric ID.

- `instance` answers 301 to `instance/`, which lists `service-accounts/` plus `id` and `zone` where the deployment supplies those values.

- `instance/service-accounts` answers 301 to `instance/service-accounts/`, which lists `default/` and `<email>/`.

- `instance/service-accounts/<account>` answers 301 to the same path with a final `/`, which lists `aliases`, `email`, `scopes` and `token`.
  With `?recursive=true` that directory answers the JSON `{"aliases":["default"],"email":"<email>","scopes":[…]}`.

- `instance/service-accounts/<account>/email` answers `<email>`, `aliases` answers `default`, and `scopes` lists `https://www.googleapis.com/auth/cloud-platform` and `https://www.googleapis.com/auth/userinfo.email`.

- `instance/service-accounts/<account>/token` answers `{"access_token":"…","expires_in":<n>,"token_type":"Bearer"}`, where `<n>` is the whole seconds the token has left.
  `?scopes=<a>,<b>` names the token's scopes.
  A request with no scopes gets `https://www.googleapis.com/auth/cloud-platform` and, when impersonating a service account, `https://www.googleapis.com/auth/userinfo.email` for Google Kubernetes Engine username resolution.

- `universe/` lists `universe-domain` and `universe_domain`, and each of the two answers `googleapis.com`.

A request's `alt` query value chooses the form of three kinds of answer, as it does on GKE's server (`metadataAnswer.serve`, `metadata.go`).
The three are a value, such as `email`, a list value, which is `aliases` or `scopes`, and a directory's listing:

- Where the first `alt` value of the request is `json`, in any letter case, the endpoint answers JSON with `Content-Type: application/json`.
  A value is a JSON string: `email` answers `"<email>"`.
  A list value and a listing are a JSON array of the lines of the text form: `aliases` answers `["default"]`, and `/computeMetadata/v1/` answers `["instance/","project/","universe/"]`.
  The JSON is on one line with no line break after it.
  A listing names only the entries that the endpoint serves, in either form.

- A request with any other `alt` value, such as `text` or `xml`, or with no `alt`, gets the text form with `Content-Type: application/text`.

- The token and an account's `?recursive=true` answer JSON whatever `alt` says.
  `?recursive=true` on any other directory answers 404 whatever `alt` says (below).

The recording holds GKE's answers to `?alt=json`, `?alt=JSON`, `?alt=text` and `?alt=xml`, read from the same pod on 2026-11-16.

The launcher sends the projected token to `https://sts.googleapis.com/v1/token` with the audience `identitynamespace:<workload_pool>:<identity_provider>` and the subject token type `urn:ietf:params:oauth:token-type:jwt`.
The launcher keeps one token for each set of scopes, for at most 16 sets, and exchanges again at the first request after that token has less than 5 minutes left.
One exchange waits at most 30 seconds.
With `service_account`, the launcher mints a token at IAM Credentials for that account only.
A Kubernetes annotation does not configure the microVM endpoint.

The endpoint serves no other path.
Unconfigured numeric project ID, instance ID, and zone are not served.
Neither are `instance/hostname`, `attributes/` paths, or `instance/service-accounts/<account>/identity`, which GKE's server answers 404 for an account bound to no Google service account.
It answers each of them 404 `Not Found`, as GKE's server answers a path it does not know, and answers `?recursive=true` on any directory but an account's the same way.
The first time it answers a path so, it logs `launcher: metadata: not served path=<path>` in the `roles` container's log, or in the `controller` container's log in the controller's pod, with no role prefix, so the log names each path a tool asked for and did not get.
It remembers at most 256 such paths, and logs no path past them.

Every path under `/computeMetadata/v1/` refuses a request without `Metadata-Flavor: Google` with 403 `Missing required header "Metadata-Flavor": "Google"`, as GKE's server does.
It refuses a request with an `X-Forwarded-For` header with 403 `Request cannot contain header: X-Forwarded-For`, also as GKE's server does, so a request a proxy forwards gets no token.
Both refusals come before anything else is read.

A failed exchange answers 500 `token exchange failed`.
For the federated path the launcher logs a bounded error reason.
For impersonation it logs only that it could not obtain the Google service account token; provider response bodies may include credentials.

The endpoint bounds how long a client may hold a connection open, so that no process in the pod holds one open without end (`httpServer`, `metadata.go`):

- A client has 10 s to send a request: its request line, its headers and any body it names.
  The 10 s start when the connection opens.
  On a connection that the client keeps open after an answer, they start again when the first bytes of the next request arrive.
  At the bound the endpoint closes the connection.
  A client that sent nothing, or a request line and part of its headers, sees the connection close with no answer.
  A client that sent part of a request line sees `400 Bad Request` and then the close.
  The endpoint reads no body.
  So a client that names a body and does not send it sees its answer at the bound, with `Connection: close`, and then the close.

- The 10 s do not bound the answer.
  They end once the request is read, so the endpoint answers a request with no body however long its token's exchange takes, 30 s at most (above).

- A connection that the client keeps open after an answer has 60 s to start its next request.
  At that bound the endpoint closes the connection, and a later request needs a new connection.

A listen that fails, as when another process of the container holds the address, logs `launcher: metadata: off reason=<error>` and sets no metadata address override in the launcher or its role generations.
If `service_account` is set, the launcher fails before starting any role.
Otherwise the pod and its roles run without the endpoint.

The endpoint was proven on 2026-11-15 against a fake Security Token Service, with the launcher's server at `127.0.0.1:8169` and each client told its address through `GCE_METADATA_HOST` and `GCE_METADATA_IP`:
Go's `cloud.google.com/go/compute/metadata` (`OnGCE`, the project id and the email) and `golang.org/x/oauth2/google` (`FindDefaultCredentials`), Python's `google-auth` 2.62.2 (`google.auth.default`), Node's `gcp-metadata` 9.2.3, and a `curl` of `instance/service-accounts/default/token`.
Each library read the project `example-project` and the fake service's token, the `curl` read that token, and the launcher logged no `not served` line.
