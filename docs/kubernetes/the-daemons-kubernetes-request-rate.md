# The daemon's Kubernetes request rate

The runtime's clients share one client-side rate limiter, 50 requests a second with a burst of 100 (`clientQPS`, `clientBurst` in `internal/runtime/sandbox/clients.go`), over every Sandbox, pod, event and Secret request it makes; a watch is never paced.
Each boot check (the Agent Sandbox install check and the layout census) runs before the runtime exists and paces itself at the same rate.
The rate is sized for a few hundred roles.
A restart has every live role's launcher say hello again, and each hello reads its role's Secret, `<sandbox>-<role>-boot`:
at 50 a second three hundred launchers' reads clear in about 4 s.
A launch, about eight requests into a running pod and about thirty when it replaces the pod, waits a fraction of a second more for each launch ahead of it.

A request waits on the limiter as long as its caller allows, a launch as long as the launch's own deadlines allow, and only then does its own 30 s bound start:
client-go starts a client's timeout after its wait on the limiter (`rest/request.go`), and the runtime's informers use clients of their own with no timeout, since one would end a watch.
A launch the limiter holds back waits its turn and is charged no launch failure.
A pod log read is the exception: it is bounded whole at 30 s, its wait on the limiter included, since client-go bounds a log stream per attempt and not across its retries.

An API server under load answers some requests overloaded or failed instead of acting on them:
API Priority and Fairness's 429, once client-go's own Retry-After retries ran out, and any 5xx, such as the 500 etcd's throttle reaches a client as (`rpc error: code = ResourceExhausted desc =
etcdserver: throttle: too many requests`).
Such an answer to one of a launch's requests refused nothing the launch did, so the runtime sends that request again after a jittered backoff (250 ms, doubling to 8 s) rather than failing the launch, and the launch goes on from that request once the server answers it.
Each request waits so for up to a boot timeout from its first overloaded answer, or until the launch step it belongs to ends when that comes first, so a try under a long throttle can take several boot timeouts, one per request it sends.
Two of a launch's waits send a request of their own, and that request ends with the wait's budget:
the wait for a Sandbox being deleted, and the read confirming the old pod is gone.
A failed launch's suspension of its Sandbox waits the server out for at most 30 s.
Each throttled request logs `sandbox runtime:
the API server answered a launch's request overloaded; sending it again after a backoff` once, naming it, and `… it had answered overloaded` once the server answers, with how many overloaded answers it waited out.
No launch failure is charged while it waits.
A request the server still answers overloaded at its deadline fails the launch with that answer, which says how often and how long it was waited out, and the failure is charged as any other is.

The rule an operator sees: a 429, a 5xx, or a timeout the server itself reports is waited out;
a refusal of the request (a 403, a 409, a 422, an admission webhook's denial) and no answer at all (the client's own timeout, a connection that never reached the server) fail the launch, charged.
The `fault.KubeResend` rule in `internal/fault/kubernetes.go` decides which answers to wait out.
A write sent again may have been applied the first time:
a Secret create refused as already existing, or an update refused as a conflict, is read and written once more, and a fenced relabel of the Sandbox refused as invalid is read again, failing the try when the Sandbox has not changed since.
While the API server refuses the informers' own lists or watches as overloaded, a launch waiting for its role launcher waits on, within its deadline, until the informers list and watch again.
Only a launch's requests wait the server out;
a sweep, a claim's suspension or a hello's credential read fails on the answer and is tried again by its own caller.
A charged launch failure is followed by the supervisor's launch backoff ([Supervision](../site/src/content/docs/legion/concepts.md#supervision)).

A role's launcher credential is read once however often its launcher says hello.
The read is single-flight per Secret of a Sandbox and outlives the hello that began it:
the hello waits for it up to 30 s and is then refused, and the launcher's next hello, a second later, joins the same read or finds what it stored.
A read that fails is logged (`sandbox runtime: a launcher Secret could not
be read; …`, naming the Secret and the error) and is not repeated for that Sandbox for 10 s;
a hello meanwhile is refused without a request, so three hundred launchers whose reads fail ask for at most thirty a second.
A launch into a kept pod reads its roles' Secrets to check their binding, and holds each bound one, so its launcher is not refused for an earlier failed read.
A pod that Agent Sandbox made again outside a launch, after an eviction or a node loss, projects the Secrets that a launch bound to the pod before it.
Its launchers hold their roles' current tokens and name a pod that no Secret binds.
The first such hello binds each role's Secret of the pod to that pod, and the launcher is accepted (`bindAtHello`, `internal/runtime/sandbox/launcher_auth.go`), when the pod is the Sandbox's current pod, the Sandbox is not Suspended, and the pod is neither being deleted nor ended.
The daemon logs `sandbox runtime: bound the role launchers of a pod made outside a launch to that pod`.
It writes each Secret once for the pod, however many of its launchers say hello, and the roles' next launches keep the pod.
Before it writes anything, it reads the hello's role Secret again and checks the hello's token against the token that Secret holds now, not against the copy the daemon keeps.
Each pod, role and token gets one binding flight of its own, and a hello never waits on a flight that another role or token started; the flights of one pod run one at a time, serialized by the pod's launch turn.
While a launch, a suspension, a release or another binding flight holds the pod's launch turn, the hello binds nothing and is refused at once, and the launcher's next hello finds what that left.
A binding holds the turn for at most 30 s: at that deadline its requests are cancelled and the turn is given back, and each Secret it bound by then stays bound.
A binding that fails is logged (`sandbox runtime: binding the role launchers of a pod made outside a launch failed; …`) and is not tried again for that pod for 10 s.
The daemon reads each Secret by name because its RBAC grants `get` and never `list` on Secrets (next section).
