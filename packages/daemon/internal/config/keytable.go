package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type keyDescriptor struct {
	Name        string
	Default     string
	RequiredBy  string
	Description string
	Read        func(value *yaml.Node, key string, file *fileConfig) error
	Positive    *positiveKey
}

type positiveKey struct {
	Value    int
	Duration func(*Config) *time.Duration
	Count    func(*Config) *int
}

func (p *positiveKey) read(value *yaml.Node, key string, file *fileConfig) error {
	read, err := readInt(value, key)
	if err != nil || read == nil {
		return err
	}
	if *read <= 0 {
		return fmt.Errorf("%s must be a positive integer", key)
	}
	if p.Duration == nil {
		file.Counts[key] = *read
		return nil
	}
	if *read > maxTimerSeconds {
		return fmt.Errorf("%s must be at most %d", key, maxTimerSeconds)
	}
	file.Durations[key] = *read
	return nil
}

func (p *positiveKey) resolve(key string, file fileConfig, cfg *Config) {
	if p.Duration == nil {
		count, named := file.Counts[key]
		if !named {
			count = p.Value
		}
		*p.Count(cfg) = count
		return
	}
	seconds, named := file.Durations[key]
	if !named {
		seconds = p.Value
	}
	*p.Duration(cfg) = time.Duration(seconds) * time.Second
}

func reads[T any](read func(*yaml.Node, string) (T, error), keep func(*fileConfig, T)) func(*yaml.Node, string, *fileConfig) error {
	return func(value *yaml.Node, key string, file *fileConfig) error {
		got, err := read(value, key)
		if err != nil {
			return err
		}
		keep(file, got)
		return nil
	}
}

func roundCap(value *yaml.Node, key string) (*int, error) { return readPositiveInteger(value, key, 0) }

var topLevelKeys = func() []keyDescriptor {
	table := []keyDescriptor{
		{
			Name: "project", Default: "none: the daemon refuses a file that names no project", RequiredBy: "yes",
			Description: "The Dispatch project key this daemon runs, which must also be a key of `projects`.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.Project = v }),
		},
		{
			Name: "state_dir", Default: "none: the daemon refuses a file that names no state directory", RequiredBy: "yes",
			Description: "The directory the daemon keeps its own state in; a relative path resolves against the configuration file's directory, and a switch of runtime needs a fresh one, since the locators a state directory holds are the runtime's own. A path that holds a line break, as the daemon resolves it, is refused: under tmux the working copy line every phase task opens with names a workspace directory under it and ends at its line break.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.StateDir = v }),
		},
		{
			Name: "postgres_dsn", Default: "`LEGION_POSTGRES_DSN` in the daemon's environment", RequiredBy: "when `LEGION_POSTGRES_DSN` is unset in the daemon's environment",
			Description: "The daemon's own record database, as a `postgres://…` connection string; the agents' conversations live in another database, which `runtime.kubernetes.session_store` names. A `default_query_exec_mode` of `exec` or `simple_protocol` is refused: in those modes pgx learns no parameter's type from the server, and the store needs that type to apply the text rule or the JSON rule to each value it writes. A URL holding an unencoded `@` after its user name and password (in the host, the database name or the query, a query value included) is refused by the key alone: that is where a password holding an `@` or a `/` leaves part of itself, which pgx reads as the host, the port, the database or a query and every connection error prints. Write each such `@` in a password, a user name or a query value as `%40` (pgx decodes it there, so `?user=sa%40project.iam` serves a Cloud SQL IAM user) and a `/` in a password as `%2F`; a database name holding an `@` is refused however it is written. So is a URL whose first `@` follows a password in its query: write a `?` in a user name or password as `%3F`. So is a value that names the postgres scheme but is no lower-case `postgres://` or `postgresql://` URL with nothing before it; any other value with a key holding a character no keyword has (only ASCII letters, digits, `_`, `.` and, after the first, `$`: a misspelt scheme such as `postgress://` or `postgresql+psycopg2://`); and a DSN, keyword or URL, with a value other than a password that pgx or the server prints (its user, database, host or hostaddr, a URL's decoded from its user info, path or query) holding `://` anywhere, a user holding a `:`, a database holding an `@`, or a host or hostaddr holding an `@`, an `=`, or a `:` in an entry that is no IP address or socket directory: pgx sends such a key to the server, or names such a value in its error, password and all. A key of a URL's query no keyword's shape has is refused too, and so is a value of any key but a password holding `://` and then an `@` anywhere after it, a URL with a user name or a password: a password can hold a `/`, `?`, `#` or space, so a URL value with an `@` in its path is refused as well. A Cloud SQL socket such as `host=/cloudsql/acme-postgres:us-central1:db`, an IPv6 host, and a password or an `sslpassword` such as `Postgres:Admin1` are kept. A keyword DSN pgx cannot parse is named by the key alone, with none of pgx's text.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.PostgresDSN = v }),
		},
		{
			Name: "port", Default: "`13370`", RequiredBy: "no",
			Description: "The TCP port the daemon's API listens on, which every pod and pane reaches it at.",
			Read:        reads(readInt, func(f *fileConfig, v *int) { f.Port = v }),
		},
		{
			Name: "bind", Default: "`127.0.0.1`", RequiredBy: "no",
			Description: "The address the daemon listens on, and the host every pod dials the worker stream at while `advertise_host` is unset; under `runtime: kubernetes` it may be `0.0.0.0`, where a daemon whose own pod restarts onto a new IP binds every interface, but never a loopback address, which no pod reaches.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.Bind = v }),
		},
		{
			Name: "advertise_host", Default: "every pod dials `bind`", RequiredBy: "no",
			Description: "The stable address every pod dials the worker stream at in `bind`'s place — an IP address or an ASCII DNS name, such as the Service that fronts a daemon whose own pod restarts onto a new IP; only `runtime: kubernetes` accepts it, since every pane dials the daemon's own unix socket.",
			Read:        reads(readAdvertiseHost, func(f *fileConfig, v *string) { f.AdvertiseHost = v }),
		},
		{
			Name: "daemon_url", Default: "`http://127.0.0.1:<port>`", RequiredBy: "when runtime is kubernetes: a pod cannot reach the daemon's loopback address",
			Description: "The daemon's API as the pods and panes it starts are told to reach it, with no trailing slash and, under Kubernetes, neither a loopback nor the unspecified address.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.DaemonURL = v }),
		},
		{
			Name: "tls_cert_file", Default: "none (serve HTTP)", RequiredBy: "when `tls_key_file` is set",
			Description: "The TLS certificate chain in PEM format. With its key, the API port serves HTTPS and the worker stream at `/stream`. A relative path resolves from `legion.yaml`. Set `daemon_url` to the HTTPS name on the certificate.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.TLSCertFile = v }),
		},
		{
			Name: "tls_key_file", Default: "none (serve HTTP)", RequiredBy: "when `tls_cert_file` is set",
			Description: "The private key in PEM format for `tls_cert_file`. A relative path resolves from `legion.yaml`.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.TLSKeyFile = v }),
		},
		{
			Name: "worker_stream_port", Default: "`port` + 1", RequiredBy: "no",
			Description: "The TCP port the worker stream listens on, which every pod's shim dials; it must differ from `port`.",
			Read:        reads(readInt, func(f *fileConfig, v *int) { f.WorkerStreamPort = v }),
		},
		{
			Name: "admission_cap", Default: "`4`, or `LEGION_ADMISSION_CAP` in the daemon's environment", RequiredBy: "no",
			Description: "How many issues, roots and children alike, can hold a slot before a new issue waits in line; an issue takes a slot when the daemon starts it and holds it while it stands in a phase that keeps one. In accepting, retro and merging, it keeps a slot only while it has a live binding to the effective review approval of its head.",
			Read:        reads(readInt, func(f *fileConfig, v *int) { f.AdmissionCap = v }),
		},
		{
			Name: "admission_p0_bound", Default: "no bound", RequiredBy: "no",
			Description: "How many P0 issues may hold a slot at once, a whole number from 1 to 2147483647; a P0 issue, one Dispatch resolves to P0 (its own priority, else the nearest issue's above it that has one), starts outside `admission_cap` and counts against this bound alone, and with no bound every P0 issue that waits only for a slot starts. A person sets another bound, or none, while the daemon runs, with `legion project set-p0-bound` or through the controller (`set_p0_bound`) on the person's cited word; it takes effect at the next admission pass with no restart and stands until it is cleared.",
			Read:        reads(readInt, func(f *fileConfig, v *int) { f.AdmissionP0Bound = v }),
		},
		{
			Name: "fact_scope", Default: "`tree`", RequiredBy: "no",
			Description: "How the daemon serializes its writes within the project: `tree` lets a write the daemon scopes to its issue trees run beside the writes of other trees, under the project barrier held shared and each of its trees' keys; `serial` runs every write under the project barrier held exclusive, one write of the project at a time. Until the daemon scopes its writes to their trees, every write holds the barrier exclusive and `tree` behaves as `serial`; once it does, `serial` is the way back from `tree` with no rollback of the image.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.FactScope = v }),
		},
		{
			Name: "controller", Default: "`operator`", RequiredBy: "no",
			Description: "Who runs the project's controller: `operator`, a person with `legion controller start`, or `daemon`, a pod the daemon launches and keeps running (a pane of its own window under `runtime: tmux`), which needs `dispatch_url`.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.Controller = v }),
		},
		{
			Name: "consumer_names", Default: "`fixed`", RequiredBy: "no",
			Description: "Only `fixed` is accepted: `legion-go-<project>-dispatch`, `-wake`, `-kept`, the two readers of the project's own wakes (`-wake-project` and `-private-wake`), the four more that `scoped_nats_intake` opens (`-project`, `-project-access`, `-private-dispatch` and `-private-project`) and the hand-off consumer's `legion-go-<token>-answers`. An absent key, or one with no value (null), uses the default. `fresh` is not supported: the daemon's database pool refuses the statements outside a transaction that fresh names need. Write `consumer_names: fixed`, or remove the key. An empty string or any other value is refused.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.ConsumerNames = v }),
		},
		{
			Name: "role_service", Default: "`false`: the Envoy listener serves the roles", RequiredBy: "when the role service serves the Legion roles of the daemon's stack",
			Description: "Which side takes the daemon's messages to roles and answers who holds a role: `true` for the Envoy role service, `false` for the Envoy listener. The daemon never tries the other side after a call that failed. It needs `dispatch_url`, `scoped_nats_intake: true` and the daemon's own service token (`nats_daemon_service_token_file`), an image whose label `org.cybermonklabs.envoy.role-rules` says 2 or more, and a release that holds the migration whose name ends in `readmitted_approval_step_key`. The daemon does not start while its row in the role service's `ENVOY_ROLE_TRUSTED_SCOPES` is missing or states another scope, and it waits, not ready, while no answer comes. A release before this key refuses it.",
			Read:        reads(readBool, func(f *fileConfig, v *bool) { f.RoleService = v }),
		},
		{
			Name: "scoped_nats_intake", Default: "`false`", RequiredBy: "when the broker uses a project-scoped NATS daemon grant",
			Description: "Use single-filter durable calls and scoped replies. Turn on before the broker entry of the daemon goes from `daemon/-/*` to `daemon/-/-`. A static NATS user needs the calls that `daemon/-/*` allows.",
			Read:        reads(readBool, func(f *fileConfig, v *bool) { f.ScopedNATSIntake = v }),
		},
		{
			Name: "controller_p0", Default: "`false`: Dispatch refuses the controller a write that makes work P0, as it refuses every other role", RequiredBy: "no",
			Description: "Whether the project's controller may make work in its own project P0 with its own broker credential. It requires `dispatch_token_broker: true`. Turning it off does not revoke the controller's status authority.",
			Read:        reads(readBool, func(f *fileConfig, v *bool) { f.ControllerP0 = v }),
		},
		{
			Name: "instructions", Default: "nothing is appended to an agent's system prompt", RequiredBy: "no",
			Description: "A Markdown file of the deployment's standing rules — required checks, deploy and smoke commands, scope — appended to every agent's system prompt; it must hold no secret. The daemon reads it at boot and again before each launch, so an edit reaches the next launch with no restart, and an edit that leaves it missing or blank keeps the text last read.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.Instructions = v }),
		},
		{
			Name: "plan_guidance", Default: "an owner's system prompt gains no guidance", RequiredBy: "no",
			Description: "A Markdown file of the deployment's guidance for the plans its owners write — which steps a task takes, which agent takes each, what a review and a test must be — appended to the system prompt of each owner alone, after its addressing and before `instructions`; Legion requires none of this guidance, and refuses a plan for its own rules alone; it must hold no secret. Boot refuses a file that is missing, unreadable or blank, a path that is not a regular file, and a file over 64 KiB. The daemon reads it at boot and again before each launch, so an edit reaches the next owner's launch with no restart, and an edit that leaves the file unusable in any of these ways keeps the text last read.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.PlanGuidance = v }),
		},
		{
			Name: "provider_keys", Default: "the agents' Oh My Pi receives no provider credential", RequiredBy: "no",
			Description: "The provider credentials every agent's Oh My Pi receives in its environment: each variable Oh My Pi reads, an upper-case environment variable name, mapped to the key of the providers Secret that holds it, or, under `runtime: tmux`, to a secretsd key or a `file:/abs/path` the daemon reads once at boot.",
			Read:        reads(readProviderKeys, func(f *fileConfig, v []ProviderKey) { f.ProviderKeys = v }),
		},
		{
			Name: "model_key_command", Default: "Claude Code uses its existing credentials, and Codex its projected token", RequiredBy: "no",
			Description: "A shell command that prints a model gateway credential for roles selected to run on Claude Code, and for the roles on Codex that `acp_roles` names. Use a command such as `cat /path/to/key`, with the file readable from the role. The program runs the command again as its cached credential expires. A role with `ANTHROPIC_API_KEY` from `provider_keys` uses that key instead.",
			Read:        reads(readKeyCommand, func(f *fileConfig, v *string) { f.ModelKeyCommand = v }),
		},
		{
			Name: "omp_invocation", Default: "`LEGION_OMP_PATH` in the daemon's environment, which names the `omp` binary directly", RequiredBy: "when runtime is tmux and `LEGION_OMP_PATH` is unset",
			Description: "How a pane starts Oh My Pi on the daemon's own host, as `mise x <tool> -- omp`, which runs the tool's own `bin/omp` (`mise where <tool>`) with the pane's launcher directory put back first on `PATH`, ahead of any directory mise puts there; `runtime: kubernetes` refuses it, since every pod runs the worker image's Oh My Pi.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.OmpInvocation = v }),
		},
		{
			Name: "omp_launch_prefix", Default: "a pane runs Oh My Pi with no prefix", RequiredBy: "no",
			Description: "An argv every pane's Oh My Pi launch is wrapped in; `runtime: kubernetes` refuses it, since every pod runs the worker image's Oh My Pi, and it may not run `secrets`, which `provider_keys` is for.",
			Read:        reads(readLaunchPrefix, func(f *fileConfig, v []string) { f.OmpLaunchPrefix = v }),
		},
		{
			Name: "operator_token_file", Default: "none: the boot refuses a daemon that names no operator token", RequiredBy: "yes",
			Description: "The file holding the operator's bearer token, which the daemon's operator routes authenticate against: `legion controller start`, every `legion claims` command, and every `legion project` and `legion intake` command present it, and `legion state` presents it, since every read of the state needs a credential, and with it names who suspended each claim nothing will wake; make it one long random string readable by its owner alone.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.OperatorTokenFile = v }),
		},
		{
			Name: "state_token_file", Default: "no service reads the state: `GET /legion/v1/state` and an issue's record admit the operator's bearer and the sessions the daemon registered alone", RequiredBy: "when Dispatch reads this daemon (a project's Legion daemon setting names it)",
			Description: "The file holding the read-only bearer Dispatch presents when it reads the daemon's state whole (`GET /legion/v1/state?view=observed`), which opens that route and an issue's record (`GET /legion/v1/issues/{key}/record`) and nothing else; make it one long random string of its own, never the operator's, and give Dispatch the same value as its file for this project (`DISPATCH_LEGION_STATE_TOKEN_DIR`).",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.StateTokenFile = v }),
		},
		{
			Name: "dispatch_url", Default: "the daemon runs no workflow", RequiredBy: "when runtime is kubernetes: the workflow is what launches every pod",
			Description: "Dispatch's service base URL. Clients append `/mcp` where needed. Setting it configures the workflow, which requires `nats_urls`, a `projects` entry for the daemon's own project and `dispatch_token_broker: true`. Under `runtime: tmux`, the shared file requirement follows `dispatch_token_file`.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.DispatchURL = v }),
		},
		{
			Name: "dispatch_token_file", Default: "none", RequiredBy: "when `dispatch_url` is configured, except under brokered Kubernetes and under brokered tmux where `worker_backends` names Codex and no Claude Code",
			Description: "The file holding the shared bearer Legion's legacy agents present to Dispatch. The daemon copies it for the panes that need it. Under brokered tmux, the Codex and Oh My Pi backends trade for their own Dispatch credentials. A Codex deployment with only those two backends leaves this file unread and makes no pane copy. With `dispatch_url` set, every other tmux deployment requires the file, also one with Oh My Pi alone.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.DispatchTokenFile = v }),
		},
		{
			Name: "dispatch_token_broker", Default: "`false`: the daemon's boot refuses a configured `dispatch_url`, since Dispatch takes a step's handoff record only from the issue project's own proven daemon", RequiredBy: "when `dispatch_url` is configured",
			Description: "Whether the daemon trades its machine identity at the secrets broker (`AGENT_SECRETS_URL` and `AGENT_SECRETS_MACHINE_IDENTITY`) for a token of the session `legion-daemon:<project>`. The setting requires `dispatch_url`. Under Kubernetes each role trades its pod's exchange identity, so `runtime.kubernetes.agent_secrets.exchange_audience` is required and `dispatch_token_file` is refused. Under tmux each Oh My Pi and Codex pane trades its own Dispatch session. Under tmux `dispatch_token_file` is required too, unless `worker_backends` names Codex and no Claude Code.",
			Read:        reads(readBool, func(f *fileConfig, v *bool) { f.DispatchTokenBroker = v }),
		},
		{
			Name: "dispatch_token_transition_file", Default: "none: a launch into a pod built before `dispatch_token_broker` was on is refused until its update round replaces the pod", RequiredBy: "no",
			Description: "The file holding the shared Dispatch token a launch into a pod built before `dispatch_token_broker` was on gets, as every launch got it before. With `envoy_token_file` set too, the pod keeps working until it is next made, and no update round opens for the missing identity alone. There a launch that needs the pod's own identity, a Codex role's or an Oh My Pi role's under `capture_session_evidence`, is still refused, and it waits. Its wait opens an update round only if the pod also has another difference that opens one: one that breaks the pod, as a missing broker enrollment does, or one of a kind that a start waits on, as a missing slot of the issue's plan is. The daemon never calls Dispatch with the token, only `dispatch_token_broker: true` takes the file, and a deployment removes it once no live launch holds a Dispatch token.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.DispatchTokenTransitionFile = v }),
		},
		{
			Name: "envoy_url", Default: "`http://127.0.0.1:9020`", RequiredBy: "when runtime is kubernetes: a pod cannot reach the loopback listener it defaults to",
			Description: "The Envoy listener the daemon and every agent reach each other through.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.EnvoyURL = v }),
		},
		{
			Name: "envoy_token_file", Default: "none: the pods receive no Envoy bearer, and the daemon presents the listener its own broker token under `runtime.kubernetes.agent_secrets.exchange_audience` and no credential elsewhere", RequiredBy: "when runtime is kubernetes and `runtime.kubernetes.agent_secrets.exchange_audience` is unset: every pod receives the Envoy bearer",
			Description: "The file holding the Envoy listener's API token; the daemon presents it to the listener and hands each pod its own copy. Under `runtime: kubernetes` with `runtime.kubernetes.agent_secrets.exchange_audience` set it may be left out: each pod's sessions then trade their own broker tokens, and the daemon trades its own pod identity at the secrets broker (`AGENT_SECRETS_MACHINE_IDENTITY`, `AGENT_SECRETS_MACHINE_TOKEN_FILE`, `AGENT_SECRETS_URL`) for a token of its session `legion-daemon:<project>`, which it presents as `Authorization: DPoP` beside a proof of each request's URL, so `envoy_url` must be the listener's own `ENVOY_PUBLIC_URL`.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.EnvoyTokenFile = v }),
		},
		{
			Name: "nats_urls", Default: "none: the daemon reads no notification stream", RequiredBy: "when runtime is kubernetes: every pod's Envoy client connects to NATS, and when `dispatch_url` is configured: the workflow's intake reads Envoy's notification stream",
			Description: "The NATS URLs the daemon and every pod's Envoy client connect to, in order and each once; the daemon reads Dispatch's issue events and each repository's GitHub events from the notification stream they carry.",
			Read:        reads(readNatsURLs, func(f *fileConfig, v []string) { f.NatsURLs = v }),
		},
		{
			Name: "native_nats_urls", Default: "none: an agent has servers for the native path only where its own `envoy.json` names them", RequiredBy: "no",
			Description: "The NATS URLs every agent's Envoy client connects to when the Envoy listener puts its session on the native path, in order and each once; each agent receives them as `ENVOY_NATIVE_NATS_URL`, and the daemon itself connects to none of them. Where one set of servers carries both paths, name it here and in `nats_urls`.",
			Read:        reads(readNatsURLs, func(f *fileConfig, v []string) { f.NativeNatsURLs = v }),
		},
		{
			Name: "nats_nkey_seed_file", Default: "the agents connect to NATS with no nkey user", RequiredBy: "no",
			Description: "The file holding the agents' NATS nkey user seed, readable by its owner alone; the daemon publishes it to the pods as the providers Secret's `NATS_NKEY_SEED`.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.NatsNkeySeedFile = v }),
		},
		{
			Name: "nats_daemon_nkey_seed_file", Default: "the daemon connects to NATS with no nkey user of its own", RequiredBy: "no",
			Description: "The file holding the NATS nkey user seed for the daemon's own connection, readable by its owner alone, which no agent receives.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.NatsDaemonNkeySeedFile = v }),
		},
		{
			Name: "nats_daemon_service_token_file", Default: "the daemon's own connection presents an nkey seed, or no credential", RequiredBy: "no",
			Description: "The file holding the token the daemon's own NATS connection presents, as user `service`, to a hub whose connections the NATS auth service admits: a projected Kubernetes ServiceAccount token for that service's audience, read afresh at each connect, whose account the broker's `BROKER_NATS_SERVICES` lists under a `daemon/-/*` entry, or under a `daemon/-/-` entry with `scoped_nats_intake`. It outranks the variable `NATS_DAEMON_SERVICE_TOKEN_FILE`, which names the file otherwise. No agent receives it; a daemon seed setting beside it refuses boot naming both, and a refusal of the token is waited out.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.NatsDaemonServiceTokenFile = v }),
		},
		{
			Name: "projects", Default: "none: a file that configures the workflow is refused without it", RequiredBy: "when any of `dispatch_url`, `dispatch_token_file` and `github_apps` is set or `dispatch_token_broker` is true, and when runtime is kubernetes: every pod works one issue of one of the projects it names",
			Description: "Each Dispatch project the daemon runs, by project key, one of them the daemon's own `project`; it names no repository to work in, since the daemon takes each issue's repository from Dispatch, which resolves it from the issue, its ancestors or the project, and an issue may name any repository both role Apps are installed on. Its block carries its default steps, memory group, experiments and the repositories whose commits carry their issue key.",
			Read: func(value *yaml.Node, key string, file *fileConfig) error {
				projects, raised, err := readProjects(value, key)
				if err != nil {
					return err
				}
				file.Projects, file.Warnings = projects, append(file.Warnings, raised...)
				return nil
			},
		},
		{
			Name: repositoryRenamesKey, Default: "no two names are one repository", RequiredBy: "no",
			Description: "The repositories that moved, each pair naming the repository as the records hold it and the repository GitHub holds it under now, which the daemon then treats as one repository wherever it compares a name; the equivalence is read-side only, and this release also writes each pair's new name over its old one on the stored records once, at boot and at the end of an issue's pod, logging the rows each table still holds on the old name, so a pair stays here until that count is zero (dispatch://INFRA-3532's own change removes the pass).",
			Read:        reads(readRepositoryRenames, func(f *fileConfig, v []ghrepo.Rename) { f.RepositoryRenames = v }),
		},
		{
			Name: leakCheckKey, Default: "`LEGION_LEAK_CHECK_REPOSITORY` and `LEGION_LEAK_CHECK_MANIFEST_SHA256` in the daemon's environment; with neither, the deployment runs no shared leak check", RequiredBy: "no",
			Description: "The deployment's shared public leak check: the repository it is published from by tag, which the daemon reads at the worker image's pin and pushes to every pod, and the check's manifest digest, one sha256 over every file it runs from; with no check named, role pods start without one and no write is refused for its absence.",
			Read:        reads(readLeakCheck, func(f *fileConfig, v *fileLeakCheck) { f.LeakCheck = v }),
		},
		{
			Name: hooksKey, Default: "one hook: every fifth move back of any kind puts the daemon's own words in front of the implementer, the tester and the reviewer", RequiredBy: "no",
			Description: "The deployment's own prompts, each naming the event it stands on, the moves back it counts, how many of them fire it, the roles its words are put in front of and those words; `hooks: []` runs none, and a file that names the key runs what it names and no default.",
			Read:        reads(readHooks, func(f *fileConfig, v *[]Hook) { f.Hooks = v }),
		},
		{
			Name: "gates", Default: "`design: [spec]`, the root issue's primary document", RequiredBy: "no",
			Description: "The design gate: the documents of a tree's root a person approves before any phase of the tree starts, any released child starts or a merger of the tree starts.",
			Read:        reads(readGates, func(f *fileConfig, v *Gates) { f.Gates = v }),
		},
		{
			Name: "github_apps", Default: "none: a file that configures the workflow is refused without it", RequiredBy: "when any of `dispatch_url`, `dispatch_token_file` and `projects` is set or `dispatch_token_broker` is true, and when runtime is kubernetes: every pod's workspace is cloned with the implement App's token",
			Description: "The implement App and the review App, each with its id and a private key or token_command. Each role's token holds its App's permissions over every repository the installation reaches.",
			Read:        reads(readGitHubApps, func(f *fileConfig, v *GitHubApps) { f.GitHubApps = v }),
		},
		{
			Name: "git_base_url", Default: "`https://github.com`: every clone and fetch reaches GitHub, and each clone's origin remote names it", RequiredBy: "no",
			Description: "The https base URL of the git server the deployment's repositories live on, under which `<owner>/<name>` is each repository: every clone, fetch and repository-cache fill reaches it, and each clone's origin remote, which the roles fetch from and push to, names it, an existing clone's included at its next provision. It takes no user information, query or fragment, and no scheme but https. GitHub's REST and GraphQL APIs are not moved by it.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.GitBaseURL = v }),
		},
		{
			Name: "git_ca_file", Default: "git trusts the system's certificate authorities alone", RequiredBy: "no",
			Description: "A PEM bundle of the certificate authorities git trusts for `git_base_url` and for no other host, which the daemon reads at boot and hands to every launch, pod workspace-init and repository cache; it is refused without `git_base_url`. The bundle reaches each git as `http.<git_base_url>/.sslCAInfo`, a defence of the deployment's processes and not a boundary against a role, which runs as the same user and sets the environment of the git it starts.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.GitCAFile = v }),
		},
		{
			Name: "runtime", Default: "`tmux`, with no block", RequiredBy: "no",
			Description: "Where the agents run: the scalar `tmux`, the daemon and every pane on one host, or a one-key mapping, `{kubernetes: {…}}`, `{tmux: {…}}` or `{actors: {…}}`, whose block the loader reads; a bare `kubernetes` or `actors` scalar is refused, since the block is the only source of what a pod or an actor needs. Under `actors` the daemon runs each issue's roles, and the project's controller, in Agent Substrate actors, and needs `tls_cert_file` and `tls_key_file`: each actor's launcher dials the worker stream over WSS, which the daemon serves only on its TLS API listener.",
			Read: func(value *yaml.Node, key string, file *fileConfig) error {
				kubernetes, tmux, actors, warnings, err := readRuntime(value)
				if err != nil {
					return err
				}
				file.Kubernetes, file.Tmux, file.Actors = kubernetes, tmux, actors
				file.Warnings = append(file.Warnings, warnings...)
				return nil
			},
		},
		{
			Name: callerRecordsKey, Default: "the daemon reads and writes no caller record, so a pod's model call takes its class from the gateway's other sources; the gateway stops counting a record 3 minutes after its `writtenAt`, so removing the block needs no other step", RequiredBy: "no",
			Description: "Where the daemon writes its project's caller record, which the model gateway reads for a call's class: the ConfigMap `<project>-callers` in the namespace `model-gateway-callers`, which the deployment makes. The daemon's identity needs get and update on `configmaps` with `resourceNames` `<project>-callers` in that namespace, and no other verb.",
			Read:        reads(readCallerRecords, func(f *fileConfig, v *CallerRecordsConfig) { f.CallerRecords = v }),
		},
		{
			Name: answersKey, Default: "the daemon answers nothing, and a message to an agent that is not running is refused", RequiredBy: "no",
			Description: "The model loop that answers a question to one of the daemon's agents that is not running — a Dispatch message or mention, a reply on the thread of its ask, another agent's Envoy message — in that agent's name, from its own conversation and on the model that conversation last ran on. This release's loader reads and checks the block and the routes file it names, and warns where it would leave the loop off; no other daemon code reads either yet, so the daemon answers nothing whatever the block says.",
			Read:        reads(readAnswers, func(f *fileConfig, v *answersFile) { f.Answers = v }),
		},
		{
			Name: roleTypesKey, Default: "Legion's five types of a step: " + codeWords(builtinTypes), RequiredBy: "no",
			Description: "The types of a step the deployment adds to Legion's five, which the state's settings show: each " + roleGrammarWords + ", none of the five and named once. A role an issue's plan defines, by its block or by a repository's role file, may have any type of that grammar.",
			Read:        reads(readRoleTypes, func(f *fileConfig, v []plan.Type) { f.RoleTypes = v }),
		},
		{
			Name: "worker_backends", Default: "every role runs on Oh My Pi", RequiredBy: "no",
			Description: "The phase workers that use another backend. Every role defaults to Oh My Pi (`omp`). Claude Code (`claude`) runs phase workers, and the architect and the controller where `acp_roles` names them. Codex (`codex`) runs the implementer, and each other role that `acp_roles` names. Configure its Responses gateway with `LEGION_CODEX_BASE_URL` and `LEGION_CODEX_MODEL`. `LEGION_CODEX_TAGS_COMMAND`, when set, is a shell command each Codex launch runs once in its own environment; Codex sends what it prints as the gateway's `x-litellm-tags` request header, and a command that fails or prints a control character stops the launch. Under tmux, `LEGION_CODEX_TOKEN_FILE` names an absolute gateway bearer-token file. Under Kubernetes an implementer on Codex that `acp_roles` does not name requires a microVM profile with `keep_volume: true` and a rotating service account token projected at `/var/run/operator/token`. A controller that a person starts runs on Oh My Pi. A role that a plan or a repository defines runs the program of the built-in role of its type where `acp_roles` names that role, and Oh My Pi otherwise.",
			Read:        reads(readWorkerBackends, func(f *fileConfig, v map[claim.Role]runtime.Backend) { f.WorkerBackends = v }),
		},
		{
			Name: codexIssuesKey, Default: "`[]`", RequiredBy: "no",
			Description: "The operator's list of exact issue keys in `project`, each named once, for example `[DEMO-123]`. A listed issue admitted for scoped Codex runs its built-in implementer on Codex. Leave `worker_backends.implementer` unset or set it to `omp`. Each selected issue needs a Kubernetes microVM with a disk workspace and a rotating service account token projected at `/var/run/operator/token`. The daemon retains that issue's volume even when the profile has `keep_volume: false`. Configure its Responses gateway with `LEGION_CODEX_BASE_URL` and `LEGION_CODEX_MODEL`, and its request tags with `LEGION_CODEX_TAGS_COMMAND` as `worker_backends` says.",
			Read:        readCodexIssues,
		},
		{
			Name: acpRolesKey, Default: "`[]`: every role gets its task over the daemon's own connection", RequiredBy: "no",
			Description: "The roles whose agent the launcher runs as a program of its own, and which read their task from Dispatch instead of taking it from the daemon. `architect`, `planner`, `implementer`, `tester`, `reviewer`, `merger` and `controller` are taken. `worker_backends` must give each role listed `omp`, the default, `claude` or `codex`. Codex needs Kubernetes. It needs no microVM and no kept volume there, `model_key_command` can take the place of its projected token, and the pods need `NATS_AUTH: broker`, because only Envoy's own program brings it its messages. Its requests carry no tags from `LEGION_CODEX_TAGS_COMMAND`. With `implementer` or a role on Codex listed, `codex_issues` must be empty. On Kubernetes each of them but `controller` needs `runtime.kubernetes.agent_secrets.exchange_audience`, with which the daemon registers the key that the agent reads its task with. `controller` needs `controller: daemon`; it has no task, and gets its first words as a message. Under tmux each such agent presents the token of `dispatch_token_file` to Dispatch, and for a role on Claude Code the daemon's machine also needs `claude-agent-acp` and `activate-role`, on `PATH` or named by `LEGION_CLAUDE_AGENT_ACP_PATH` and `LEGION_ACTIVATE_ROLE_PATH`. A role that is not listed keeps the way in which the daemon sends it the text of its task.",
			Read:        reads(readACPRoles, func(f *fileConfig, v []claim.Role) { f.ACPRoles = v }),
		},
		{
			Name: "role_config_files", Default: "no role-specific overlays are configured", RequiredBy: "no",
			Description: "Oh My Pi settings overlays one role names and no other — a model fallback chain for the roles whose output a machine checks, say: each key a role, each value absolute paths that role's `PI_CONFIG_FILES` names after the overlays every role names, so each outranks those.",
			Read:        reads(readRoleConfigFiles, func(f *fileConfig, v map[claim.Role][]string) { f.RoleConfigFiles = v }),
		},
		{
			Name: "models", Default: "no model is listed", RequiredBy: "no",
			Description: "The models a role an owner's plan defines may name, in the order an operator reads them back: each one word, as the role's harness takes it, and each named once; `legion config check`, the served settings and the owner read this one list.",
			Read:        reads(readModels, func(f *fileConfig, v []string) { f.Models = v }),
		},
		{
			Name: "capabilities", Default: "every capability the deployment leaves open is reported open", RequiredBy: "no",
			Description: "The worker capabilities this deployment decides rather than closes: under `decided`, each capability the report would leave open mapped to the reason the boot and `legion state` then show in the gap's place.",
			Read:        reads(readCapabilities, func(f *fileConfig, v *Capabilities) { f.Capabilities = v }),
		},
		{
			Name: "worker_wakes_per_minute", Default: "`0`", RequiredBy: "no",
			Description: "The daemon paces role starts and work that wakes running sessions only if this key sets a positive rate in wakes per minute.",
			Read:        reads(readInt, func(f *fileConfig, v *int) { f.WorkerWakesPerMinute = v }),
		},
		{
			Name: "worker_wake_burst", RequiredBy: "no",
			Description: "How many wakes may leave at once before `worker_wakes_per_minute` holds the next one back; a burst below 1 is refused.",
			Positive:    &positiveKey{Value: 1, Count: func(c *Config) *int { return &c.WorkerWakeBurst }},
		},
		{
			Name: "linger_hours", Default: "`72`", RequiredBy: "no",
			Description: "How many hours a closed root's tree lingers before the daemon retires it, which is also where a claim carried out of that tree has its stop bounded; decimals allowed.",
			Read:        reads(readHours, func(f *fileConfig, v *time.Duration) { f.Linger = v }),
		},
		{
			Name: "pod_update_grace_minutes", Default: "`30`", RequiredBy: "no",
			Description: "How many minutes a project release waits for the roles of each pod before it cuts the turns that still run, unless `legion release --bound` names another bound; decimals allowed. Pod update rounds do not read it: a round waits, with no time limit, until nothing holds its pod.",
			Read:        reads(readMinutes, func(f *fileConfig, v *time.Duration) { f.PodUpdateGrace = v }),
		},
		{
			Name: "goal_check_interval_minutes", Default: "`60`", RequiredBy: "no",
			Description: "How many minutes apart the daemon wakes a root's architect for its goal check while the root's goal is open; decimals allowed.",
			Read:        reads(readMinutes, func(f *fileConfig, v *time.Duration) { f.GoalCheckInterval = v }),
		},
		{
			Name: "stalled_tree_notice_hours", Default: "`6`", RequiredBy: "no",
			Description: "How many hours without movement a running tree waits before the daemon tells the root's architect; decimals allowed. An invalid value uses the default and logs a warning.",
			Read: func(value *yaml.Node, key string, file *fileConfig) error {
				hours, err := readHours(value, key)
				if err != nil {
					file.Warnings = append(file.Warnings, fmt.Sprintf("%v; using the default of %s", err, DefaultStalledTreeNotice))
					return nil
				}
				file.StalledTreeNotice = hours
				return nil
			},
		},
		{
			Name: "pod_update_max_open_rounds", Default: "no limit at all: the daemon opens a round for any number of issues at once", RequiredBy: "no",
			Description: "How many issues may hold an open pod-update round at once, a round being the ask, to each role of its issue that it waits for, to push its work, let its subagents and background jobs finish or stop them, push what they made and wait.",
			Read:        reads(roundCap, func(f *fileConfig, v *int) { f.PodUpdateMaxOpenRounds = v }),
		},
		{
			Name: "pod_update_rounds_per_minute", Default: "no limit at all: a sweep opens as many rounds as it has issues for", RequiredBy: "no",
			Description: "How many pod-update rounds one sweep of the daemon opens; a sweep within 50 seconds of the last opening opens none.",
			Read:        reads(roundCap, func(f *fileConfig, v *int) { f.PodUpdateRoundsPerMinute = v }),
		},
		{
			Name: "controller_wake_interval_seconds", RequiredBy: "no",
			Description: "How often the daemon wakes the project's controller.",
			Positive:    &positiveKey{Value: 3600, Duration: func(c *Config) *time.Duration { return &c.ControllerWakeInterval }},
		},
		{
			Name: "controller_session_max_age_hours", Default: "`72`", RequiredBy: "no",
			Description: "Under `controller: daemon`, how many hours old the project controller's session may grow, read from its ID or counted from its first registration where the ID tells no time, before a launch the daemon makes of it starts a fresh session instead of resuming it: every launch of the controller that no operator's request raised, a death's, a launch failure's, a pod update's or displacement's, a stale-plugin refresh's, the keeper's retry or resume, and the boot relaunch of an unfinished launch among them. The daemon stops no live controller for its age. A task an operator delivers to a queued controller, whose session ended, or the operator's retry of a controller held for failed launches, keeps the session. The fresh session is told which session it replaces and why. Decimals allowed; `0` turns the rule off.",
			Read:        reads(readHoursOrOff, func(f *fileConfig, v *time.Duration) { f.ControllerSessionMaxAge = v }),
		},
		{
			Name: "launch_failure_limit", RequiredBy: "no",
			Description: "How many failed launches, and deaths of a ready agent while it had work outstanding, a claim takes before the daemon fails it.",
			Positive:    &positiveKey{Value: 3, Count: func(c *Config) *int { return &c.LaunchFailureLimit }},
		},
		{
			Name: "prompt_failure_limit", RequiredBy: "no",
			Description: "How many prompts in a row a worker may acknowledge without taking a turn or answering before the daemon retires its process; a prompt the worker answered is not counted and ends the run. It is also how many sends of one task may fail with an answer other than a busy answer before the issue's architect is told, once for the task, with a worker-stalled notice.",
			Positive:    &positiveKey{Value: 3, Count: func(c *Config) *int { return &c.PromptFailureLimit }},
		},
		{
			Name: "prompt_retire_limit", RequiredBy: "no",
			Description: "How many times a worker is retired and relaunched over prompts it acknowledged without taking a turn or answering before the daemon fails its claim; an answer leaves the count as it is, and it goes back to zero only when a turn starts, when the pending task is delivered (a turn took it), or when a production check look's report is recorded.",
			Positive:    &positiveKey{Value: 2, Count: func(c *Config) *int { return &c.PromptRetireLimit }},
		},
		{
			Name: "worker_boot_timeout_seconds", RequiredBy: "no",
			Description: "How long a launch waits for a role's launcher to connect — the image pull's bound, and how long a pod may stay `Pending` and unschedulable before the boot watchdog reads it dead; a GKE deployment, where a pod waits for a node of its own and pulls cold, needs a larger one.",
			Positive:    &positiveKey{Value: 120, Duration: func(c *Config) *time.Duration { return &c.WorkerBootTimeout }},
		},
		{
			Name: "worker_boot_registration_deadline_intervals", RequiredBy: "no",
			Description: "How many `worker_boot_timeout_seconds` the registration deadline is: an agent whose process is alive but which has not registered, or not said it is ready, within the product is retired and counted as a launch failure.",
			Positive:    &positiveKey{Value: 3, Count: func(c *Config) *int { return &c.WorkerBootRegistrationDeadlineIntervals }},
		},
		{
			Name: "worker_rpc_timeout_seconds", RequiredBy: "no",
			Description: "How long each request on the worker stream waits for its answer, the one reconnect that judges a dead worker among them; it also sizes how long the intake gives one fact's handling.",
			Positive:    &positiveKey{Value: 5, Duration: func(c *Config) *time.Duration { return &c.WorkerRPCTimeout }},
		},
		{
			Name: "worker_stop_timeout_seconds", RequiredBy: "no",
			Description: "How long a role's stop gives its agent to exit before the daemon kills it, which under Kubernetes is also the pod's termination grace. Under Kubernetes and actors the role's launcher ends its shim when this grace runs out, so the shim's own stop must fit inside it, and the loader refuses a shorter value than that stop needs.",
			Positive:    &positiveKey{Value: 20, Duration: func(c *Config) *time.Duration { return &c.WorkerStopTimeout }},
		},
		{
			Name: "tool_call_limit_seconds", RequiredBy: "no",
			Description: "How long a tool call of an agent in `acp_roles` may take. The launcher then cancels the turn, and the agent goes on in a new turn that names the call. A call with a longer time limit of its own gets that limit and five minutes more.",
			Positive:    &positiveKey{Value: 3600, Duration: func(c *Config) *time.Duration { return &c.ToolCallLimit }},
		},
		{
			Name: "wait_call_limit_seconds", RequiredBy: "no",
			Description: "The same limit for a tool call that waits for a subagent or a background job.",
			Positive:    &positiveKey{Value: 14400, Duration: func(c *Config) *time.Duration { return &c.WaitCallLimit }},
		},
		{
			Name: "model_call_limit_seconds", RequiredBy: "no",
			Description: "The same limit for a call of the model: how long a turn may go on with no open tool call and nothing new from the model.",
			Positive:    &positiveKey{Value: 7200, Duration: func(c *Config) *time.Duration { return &c.ModelCallLimit }},
		},
		{
			Name: "tree_stop_timeout_seconds", RequiredBy: "no",
			Description: "How long the stop of a tree's root process waits for that process to be gone before the stop reports what it found.",
			Positive:    &positiveKey{Value: 60, Duration: func(c *Config) *time.Duration { return &c.TreeStopTimeout }},
		},
		{
			Name: "slow_command_timeout_seconds", RequiredBy: "no",
			Description: "How long the daemon's slow commands run: the cluster check, each operation of the pane-user probe (at most one minute), the read of an issue pod's workspace before a release or a launch's own replacement takes the pod, and each attempt of the boot's image probe, which takes `worker_boot_timeout_seconds` plus 60 seconds instead wherever that is larger. A pod update round's workspace read has at least 30 minutes, or this setting when it is longer.",
			Positive:    &positiveKey{Value: 300, Duration: func(c *Config) *time.Duration { return &c.SlowCommandTimeout }},
		},
		{
			Name: "probe_interval_seconds", RequiredBy: "no",
			Description: "How often the runtime sweeps every recorded process, which is also how often a launch or relaunch the store refused is tried again.",
			Positive:    &positiveKey{Value: 30, Duration: func(c *Config) *time.Duration { return &c.ProbeInterval }},
		},
	}
	for i := range table {
		if row := &table[i]; row.Positive != nil {
			row.Default, row.Read = fmt.Sprintf("`%d`", row.Positive.Value), row.Positive.read
		}
	}
	return table
}()

var topLevelByName = func() map[string]*keyDescriptor {
	byName := make(map[string]*keyDescriptor, len(topLevelKeys))
	for i := range topLevelKeys {
		byName[topLevelKeys[i].Name] = &topLevelKeys[i]
	}
	return byName
}()

type member struct {
	Name        string
	Default     string
	RequiredBy  string
	Description string
}

type memberGroup struct {
	Path    string
	Members []member
}

func (g memberGroup) topLevel() string {
	if cut := strings.IndexAny(g.Path, ".["); cut >= 0 {
		return g.Path[:cut]
	}
	return g.Path
}

func podDefault(side, issue, controller string) string {
	return "the daemon's own " + side + " for that pod: `" + issue + "` for an issue pod, `" + controller + "` for the controller's"
}

func codeWords[W ~string](words []W) string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = "`" + string(word) + "`"
	}
	return strings.Join(quoted, ", ")
}

var nestedKeys = []memberGroup{
	{Path: "gates", Members: []member{
		{Name: "design", Default: "`[spec]`, the root issue's primary document, which the word `root-issues` also means", RequiredBy: "no",
			Description: "The design gate's steps, in the order a person approves them: `criteria` (the root issue's Verification document) and `spec` (its primary document); the empty list skips the approval, which the word `off` also means, and any other word, or a step named twice, is refused. `decisions` is refused by name: the step is gone, and decisions are nodes of the spec, which `spec` gates."},
	}},
	{Path: repositoryRenamesKey + "[]", Members: []member{
		{Name: "from", Default: "none: a pair that names no `from` is refused", RequiredBy: "yes",
			Description: "The repository as it was, which every record Legion already holds names; compared without case."},
		{Name: "to", Default: "none: a pair that names no `to` is refused", RequiredBy: "yes",
			Description: "The repository it moved to, which GitHub's events name and which the daemon calls GitHub under; compared without case."},
	}},
	{Path: leakCheckKey, Members: []member{
		{Name: "repository", Default: "`LEGION_LEAK_CHECK_REPOSITORY` in the daemon's environment", RequiredBy: "when `manifest_sha256` is set: the two are set together or not at all",
			Description: "The repository the shared public leak check is published from, as `owner/name`: its `leak-check` directory at the tag the worker image pins (`LEGION_LEAK_CHECK_TAG`) is what the daemon reads, with a read-only token of its implement App, and pushes to every pod."},
		{Name: "manifest_sha256", Default: "`LEGION_LEAK_CHECK_MANIFEST_SHA256` in the daemon's environment", RequiredBy: "when `repository` is set: the two are set together or not at all",
			Description: "The check's manifest digest at that tag, 64 lowercase hex digits: the SHA-256 of the `sha256sum` output for the tag's home files in `shared/leakcheck/install-files.txt` order. For `leak-check-v69` and later, run `(cd leak-check && sha256sum public-leak-check.sh public_leak_check.py README.md must-pass-lines.txt gitleaks.toml) | sha256sum`. For earlier tags, omit `gitleaks.toml`. Every role is told it, a role pod starts no agent unless its install's manifest digest is it, and a role refuses every write for want of a check or under a check whose manifest digest is anything else, so a launcher script edited beside an unchanged program is refused. It does not decide which `legion gh` calls the check alone reads: a call that writes nothing is read so only where the check's program hashes to the digest the release's read rule was proven against, which the release compiles in."},
	}},
	{Path: hooksKey + "[]", Members: []member{
		{Name: "name", Default: "none: a hook that names no `name` is refused", RequiredBy: "yes",
			Description: "The hook's own name, which every prompt it publishes carries and which is named once in the file."},
		{Name: "on", Default: "none: a hook that names no `on` is refused", RequiredBy: "yes",
			Description: "The event the hook stands on: `work_back`, a move to an earlier phase, is the one event the daemon has."},
		{Name: "moves", Default: "`any`, every move back", RequiredBy: "no",
			Description: "The moves back the hook counts, each written `<from>-<to>` of two workflow phases, or the word `any`; the empty list is refused, since it selects nothing."},
		{Name: "every", Default: "none: a hook that names no `every` is refused", RequiredBy: "yes",
			Description: "How many of the moves it counts fire the hook: it fires when those counts, added up, are a whole multiple of this number."},
		{Name: "roles", Default: "none: a hook that names no `roles` is refused", RequiredBy: "yes",
			Description: "The roles its words are put in front of, at least one, each one of implementer, tester, reviewer, planner and merger; the architect is refused, since the daemon's own wake to an architect is a notice."},
		{Name: "prompt", Default: "the words come from `prompt_file`", RequiredBy: "when the hook names no `prompt_file`: a hook carries the words it puts in front of its roles",
			Description: "The words themselves, written in the file."},
		{Name: "prompt_file", Default: "the words come from `prompt`", RequiredBy: "when the hook names no `prompt`: a hook carries the words it puts in front of its roles",
			Description: "A file the words are read from at boot, resolved against the directory of the file that set it, as `instructions` is; a missing, unreadable or empty one refuses the boot."},
	}},
	{Path: "capabilities", Members: []member{
		{Name: "decided", Default: "every capability the deployment leaves open is reported open", RequiredBy: "no",
			Description: "Each worker capability this deployment decides, mapped to the reason the capability report shows in the gap's place."},
	}},
	{Path: "github_apps", Members: []member{
		{Name: "implement", Default: "none: a file that names no implement App is refused", RequiredBy: "yes",
			Description: "The App the implement role works as — the implementer, the merger and each role of an issue's plan of the type implementation — whose token clones every pod's workspace and pushes and lands the change; with two Apps, no review of Legion's reviewer comes from it."},
		{Name: "review", Default: "none: a file that names no review App is refused, unless `one_app_for_both_roles` is true, which gives the review role the implement App", RequiredBy: "when `one_app_for_both_roles` is not true",
			Description: "The App every other role works as — architect, planner, tester, reviewer and each role of an issue's plan of another type or of none — whose token writes the reviews and the check runs the implement App may not."},
		{Name: "one_app_for_both_roles", Default: "false: the review role works as the review App, and the boot refuses one App for both roles", RequiredBy: "no",
			Description: "A project's switch to one App: set true, every role works as the implement App, so `review` may be left out and a `review` that names another `app_id`, credential or `installations` than `implement` is refused. With a key, each role's token holds its own role's permissions; an App on `token_command` gives every role what its command's profile releases, and the daemon does not narrow it to the role's set. The boot reads that App's login and installations once for both roles and takes its login as the reviewer's, and a review from another account decides a round only where GitHub gives that account the type `User`. GitHub refuses an App's approval of a pull request the App opened, so switch a project only once no repository and base branch it merges into requires an approval that the review App can give."},
	}},
	{Path: "github_apps.<APP>", Members: []member{
		{Name: "app_id", Default: "none: an App that names no id is refused", RequiredBy: "yes",
			Description: "The App's numeric id, which every token the daemon mints from it is asked for under."},
		{Name: "private_key", Default: "the App's credential comes from one of the other three keys", RequiredBy: "when the App names none of `private_key_command`, `private_key_secret` and `token_command`: an App carries exactly one credential",
			Description: "The App's private key as the PEM itself, which the daemon mints each agent's token with."},
		{Name: "private_key_command", Default: "the App's credential comes from one of the other three keys", RequiredBy: "when the App names none of `private_key`, `private_key_secret` and `token_command`: an App carries exactly one credential",
			Description: "A command the daemon runs whose output is that PEM, for a key kept outside this file."},
		{Name: "private_key_secret", Default: "the App's credential comes from one of the other three keys", RequiredBy: "when the App names none of `private_key`, `private_key_command` and `token_command`: an App carries exactly one credential",
			Description: "The secretsd key holding that PEM, as one key name with no whitespace in it."},
		{Name: "token_command", Default: "the App's credential comes from one of the other three keys", RequiredBy: "when the App names none of `private_key`, `private_key_command` and `private_key_secret`: an App carries exactly one credential",
			Description: "A command that prints an installation token the daemon uses in the App's place; its own answer names each installation, which is why `installations` may not be set beside it."},
		{Name: "app_operations_url", Default: "none: boot reads the App's identity from a released token and rate readings skip this App", RequiredBy: "when `app_operations_token_file` is set",
			Description: "Cipher's base URL for reading the App's identity and installations under `token_command`. The URL has no path, query, fragment or user and uses HTTPS unless its host is a loopback address."},
		{Name: "app_operations_token_file", Default: "none", RequiredBy: "when `app_operations_url` is set",
			Description: "Absolute path of the daemon's projected account token for Cipher. Cipher must list the account as `legion-daemond` and bind that caller to this App."},
		{Name: "installations", Default: "the daemon finds each owner's installation itself", RequiredBy: "no",
			Description: "The App's installation id for each owner, where the deployment pins them rather than letting the daemon look each one up."},
	}},
	{Path: "projects.<KEY>", Members: []member{
		{Name: "commit_issue_trailer_repos", Default: "a pane stamps no commit with its issue key", RequiredBy: "no",
			Description: "The repositories whose commits carry their issue key, as the `Dispatch: <KEY>` trailer the pane's jj appends, so a squash landing the branch carries the key; the load checks each name's shape and refuses two names of one repository, and a pane working any other repository stamps nothing."},
		{Name: "default_steps", Default: "`[" + strings.Join(plan.DefaultStepWords, ", ") + "]`, today's line up to the owner's acceptance, the tester before the reviewer", RequiredBy: "no",
			Description: "The steps a task runs when its plan block names neither steps nor a sub-owner, and the steps of the plan Legion selects itself for an admitted issue that holds no plan, one task for each step; that plan leaves out the planning and implementation steps for an issue opened from a pull request, and an issue whose experiment's group is `owner-alone`, if it was not opened from a pull request, gets its owner's implementer and acceptance tasks instead, and one opened from a pull request gets only its owner's acceptance, which merges that pull request. Each entry is one step: a role, or a role and the key of its agent, as `acceptance:owner`; Legion's merge, with its retro beside it, follows them, and the loader refuses an empty list and each list this release would refuse as a task's steps, with the reason. Joins written with `+` remain in the grammar but this release refuses them through the same plan check. A key keeps its agent's name on each issue that runs these steps, as a plan's key does. A later plan's unkeyed step of that name's role gets a separate agent name, the role's first free numbered name (`<role>-2`), and leaves the key its name. The agent runs on its own claim and in its own session. Legion does not refuse the plan for this collision of agent names. Name it only once every daemon that reads the file runs this release: an earlier daemon refuses the whole file (`Unknown key \"projects.<KEY>.default_steps\"`), and a daemon of the release before the one that takes keys refuses a key on a step but `acceptance:owner`, so remove each such key before a rollback past it."},
		{Name: "deploys", Default: "", RequiredBy: "no",
			Description: "Removed: the daemon no longer wakes a production check from a deploy run, so the workflows this key names configure nothing; a project that still sets it is warned about once at boot and the key is read for nothing."},
		{Name: "experiments", Default: "every tree and issue of the project runs on the deployment's own settings", RequiredBy: "no",
			Description: "The experiments this project draws its trees and issues into, by name, each naming the arms it compares and what an arm gives the units drawn into it."},
		{Name: "memory", Default: "no tree of the project is drawn into a memory group", RequiredBy: "no",
			Description: "What each tree this project opens runs with: which new trees are drawn into the memory group, and the overlays and instructions a drawn tree's roles then carry."},
		{Name: "production_check", Default: "`tester`", RequiredBy: "no",
			Description: "Accepted for compatibility. This setting does not schedule a production check. Verification checks come from the approved Verification document."},
		{Name: "review_on_github", Default: "`approve`", RequiredBy: "no",
			Description: "The review this project's reviewer submits on GitHub. `approve` submits an approval or a request for changes. `comment` submits a COMMENT. In both modes the reviewer reports a pass or fail for the reviewed revision to Dispatch."},
	}},
	{Path: "projects.<KEY>.memory", Members: []member{
		{Name: "mode", Default: "`off`", RequiredBy: "no",
			Description: "Which of the project's new trees are drawn into the memory group: `off` none, `on` every one, `random` a fair coin for each; the draw is made once, when the tree's lifecycle row is created, and the tree keeps it for its whole life."},
		{Name: "config_files", Default: "none: a mode other than `off` is refused without them", RequiredBy: "when `mode` is `on` or `random`: a memory-group role reads its memory from these files",
			Description: "Oh My Pi settings for every role of a memory-group tree, as absolute paths. They follow the operator and role overlays in `PI_CONFIG_FILES`. For Kubernetes, each path must be a file a pod mount carries."},
		{Name: "instructions", Default: "a memory-group role's system prompt gains nothing", RequiredBy: "no",
			Description: "One Markdown file on the daemon's own disk, never a pod mount, whose text the daemon reads at boot, and again before each launch, and appends to every memory-group role's system prompt, after the deployment's own instructions."},
	}},
	{Path: "projects.<KEY>.experiments.<NAME>", Members: []member{
		{Name: "mode", Default: "`off`", RequiredBy: "no",
			Description: "The arm each new unit receives: `off` no arm, `on` the one `on_variant` names, `random` one drawn by weight, or `hash` one picked by issue key and weight. `hash` requires `unit: issue` and uses the experiment name as its GrowthBook v2 seed. The unit keeps its recorded draw."},
		{Name: "unit", Default: "`tree`", RequiredBy: "no",
			Description: "What the experiment draws one at a time: a whole `tree`, or each `issue` on its own."},
		{Name: "live_trial", Default: "`false`", RequiredBy: "no",
			Description: "Set to `true` on an issue-level hash experiment to let its Oh My Pi launches journal the intended instruction text for recorded hash assignments. This journal does not confirm provider delivery."},
		{Name: "starts_at", Default: "none: a block with `mode: hash` must name a timestamp", RequiredBy: "when `mode` is `hash`",
			Description: "The earliest eligible Dispatch issue creation time, inclusive, in UTC RFC 3339 with whole seconds and a `Z` suffix. `starts_at` applies to `mode: hash` trials and `mode: on` issue rollouts. Earlier issues and issues without a known creation time are not enrolled."},
		{Name: "ends_at", Default: "no upper cutoff", RequiredBy: "no",
			Description: "The exclusive creation-time bound for a dated trial or rollout, in UTC RFC 3339 with whole seconds and a `Z` suffix. It must be later than `starts_at`. Recorded arms do not change."},
		{Name: "roles", Default: "every issue role", RequiredBy: "no",
			Description: "The Legion issue roles whose launches load the experiment's arms; a launch of another role loads none of this experiment's overlays or instructions while its unit keeps the arm it drew, so the roles that judge the work can stay out of what the experiment changes."},
		{Name: "on_variant", Default: "none: a block whose mode is `on` is refused without it", RequiredBy: "when `mode` is `on`: that mode gives every unit one named variant",
			Description: "The variant `mode: on` gives every unit, which must be one this experiment lists."},
		{Name: "variants", Default: "none: a block that lists no variant is refused", RequiredBy: "yes",
			Description: "The arms the experiment draws among. A declaration with `mode: on` and `starts_at` may list just the shipped variant. Other declarations need at least two arms unless their mode is `off`."},
	}},
	{Path: "projects.<KEY>.experiments.<NAME>.variants[]", Members: []member{
		{Name: "name", Default: "none: an arm that names no name is refused", RequiredBy: "yes",
			Description: "The arm's name, 1 to 32 characters of a-z, 0-9 and `-`, which every draw into it records and which the experiment names once."},
		{Name: "weight", Default: "`1`", RequiredBy: "no",
			Description: "This arm's relative weight for `random` and `hash` draws, as a whole number above zero. For `hash`, all weights must total at most 9007199254740991, the largest exactly representable safe integer in JavaScript."},
		{Name: "config_files", Default: "a unit drawn into this arm names no overlay of the arm's own", RequiredBy: "no",
			Description: "Absolute paths to Oh My Pi settings for roles the experiment reaches (`roles`). The runtime loads these files after the operator and role overlays. An arm with no files gives the experiment a control."},
		{Name: "instructions", Default: "a role of a unit drawn into this arm gains nothing", RequiredBy: "no",
			Description: "One Markdown file on the daemon's own disk, which the daemon reads at boot, and again before each launch, and appends to the system prompt of each role the experiment reaches (`roles`) of a unit drawn into this arm."},
		{Name: "plan", Default: "the arm sets nothing: its issues run as with no experiment", RequiredBy: "when another arm of the experiment names it: each arm of an experiment that sets it names how its issues are done",
			Description: "How the issues of this arm are done: `owner` writes its plan, `default` normally runs the project's default steps, and `owner-alone` is done by its owner alone, as both its implementer and its acceptance. An `owner-alone` issue opened from a pull request gets only its owner's acceptance, which merges that pull request. Once Legion has selected this arm's plan for a `default` or `owner-alone` issue, its owner can change only the text of its work task: `implementer`, or `default` in a plan moved into Dispatch from an earlier daemon's record; `register_plan` answers a version that changes more with `409 PLAN_REFUSED`. An experiment that names it must draw for each issue (`unit: issue`), and `experiments.memory` may not name it."},
	}},
	{Path: tmuxKey, Members: []member{
		{Name: "pane_env", Default: "a pane is told what the runtime tells it, over the daemon's own environment less the names Legion owns", RequiredBy: "no",
			Description: "Plain variables added to every pane's environment, by name, over the daemon's own environment, which a pane otherwise inherits whole less the names Legion owns; `PATH` and the four `XDG_*` directories are the operator's to set here, and refused are a name the runtime sets itself, the git identity, a launch secret's `_FILE` pointer, a variable that places Oh My Pi's sessions, a provider key, a credential-shaped name and a URL value carrying a password, since a secret reaches a pane as a file and never as a value on tmux's command line."},
		{Name: "pane_user", Default: "every pane runs as the daemon's own Unix user, and so reads every key the daemon reads", RequiredBy: "no",
			Description: "The Unix user every pane runs as, through a sudo rule the operator writes for the daemon's user; the daemon must be a member of that user's own group, the state the panes share is given that group, a pane carries that user's `HOME`, `USER` and `LOGNAME` and writes under `<state_dir>/panes`, and boot refuses a user that is root or the daemon's own, a daemon outside the group, and any key of the daemon's that the user can read."},
		{Name: "pi_config_files", Default: "no operator-wide pane overlays are configured", RequiredBy: "no",
			Description: "Oh My Pi settings overlays every pane names in `PI_CONFIG_FILES`, in file order and before the pane's own `role_config_files`, each kept as a path: a relative path resolved against this file's directory, and against the working directory too where this file was named by a relative path, and an absolute one kept as written; a path holding `:` is refused, since that is what separates the overlays the variable names."},
		{Name: "take_over", Default: "the tmux runtime refuses a claim another runtime recorded", RequiredBy: "no",
			Description: "The runtime whose claims this daemon takes over from the project's store while a project moves onto this host, `kubernetes` being the one value accepted; stop every process of that runtime first."},
		{Name: "session_store", Default: "`files`", RequiredBy: "no",
			Description: "Where every pane's Oh My Pi is to keep its sessions: `files`, on the daemon's own host, or `postgres`, as rows of the database `session_dsn_file` names; any other value is refused. This release's loader reads and checks the key, and no daemon code reads it yet, so every pane keeps its sessions as files whatever it says."},
		{Name: "session_dsn_file", Default: "none: `postgres` is refused without it", RequiredBy: "when `session_store` is `postgres`",
			Description: "The file holding the `postgres://` URL of that database, kept as a path: a relative path resolved against this file's directory, and against the working directory too where this file was named by a relative path, and an absolute one kept as written; the loader does not read the file, and no daemon code reads it yet. Panes are to read it, so give its login no rights beyond that database; `files` refuses the key rather than leaving it inert."},
	}},
	{Path: actorsKey, Members: []member{
		{Name: "api_address", Default: "none: a block that names no address is refused", RequiredBy: "yes",
			Description: "The HTTPS origin of Agent Substrate's control API, `https://<host>[:port]` with a lowercase DNS name and no user, path, trailing slash, query or fragment, not a bare `host:port`: the daemon dials it over gRPC with TLS, at port 443 where it names none, to make, suspend, resume and delete its actors, trusting the system's certificate authorities for a certificate of its host."},
		{Name: "api_token_file", Default: "none: a block that names no token file is refused", RequiredBy: "yes",
			Description: "A clean absolute path to the file of the bearer token the daemon sends the control API with each call, less the white space around it: the daemon reads it at each call, so a token rotated in place is sent from the next call, and refuses to start while the file is missing or empty. The token goes only to the control API, over TLS, and never to an actor."},
		{Name: "issue_template", Default: "none: a block that names no template is refused", RequiredBy: "yes",
			Description: "The name of the actor template CI wrote for the project's issue actors, a DNS label: the template sets the image, PID 1's command `legion launcher --actor …`, the resources and the volume, and the daemon writes no template."},
		{Name: "controller_template", Default: "none: a block that names no template is refused", RequiredBy: "yes",
			Description: "The name of the actor template CI wrote for the project's controller actor, a DNS label."},
		{Name: "worker_stream_host", Default: "none: a block that names no host is refused", RequiredBy: "yes",
			Description: "The DNS name of the project's worker stream, in lowercase, with no scheme, port or path: an actor's launcher dials it over WSS, and the actor token it says hello with has the audience `https://` and this name."},
		{Name: "worker_stream_ca_file", Default: "none: a block that names no file is refused", RequiredBy: "yes",
			Description: "The clean absolute path inside an actor, which its template provides, of the PEM bundle that each role's worker shim trusts for the worker stream (`LEGION_WORKER_STREAM_CA_FILE`): the daemon reads no such file itself."},
		{Name: "session_dsn_file", Default: "none: a block that names no file is refused", RequiredBy: "yes",
			Description: "The clean absolute path inside an actor, a file in a directory of its own directly under `/var/run/legion`, which the launcher writes at each start: there each role reads the session store's `postgres://` URL with the actor database login (`OMP_SESSION_SQL_DSN_FILE`). The actor's launcher has role-init write it, mode 0400, in a memory filesystem of the role's own that it mounts over that directory, owned by the role's user: the launcher's uid, which every role of the actor maps its own user to, so a role's file is its own by its mount namespace and not by its uid. Each Oh My Pi and Claude Code start keeps its session there, and the launcher resumes a session only from that URL, which it takes from the start."},
		{Name: "daemon_session_dsn_file", Default: "none: a block that names no file is refused", RequiredBy: "yes",
			Description: "The clean absolute path, in the daemon's own pod, of the file that holds the project's actor database login for its own session database, one line `postgres://` URL: the daemon reads it at each role start, so a rotation reaches the next start, and sends it with the start to the role's launcher, which writes it at `session_dsn_file`. A start whose file is missing, empty or more than one line is refused, and no log or error holds the URL."},
		{Name: "env", Default: "an actor's roles are told only what the runtime tells them", RequiredBy: "no",
			Description: "Plain variables every role of an actor is told, as `runtime.kubernetes.pod.env` is for a pod: the model route's `PI_CONFIG_FILES` and endpoint settings among them. A credential-shaped name is refused: an actor's roles sign in with its actor token."},
		{Name: "actor_token_issuers", Default: "none: a block that names no issuer is refused", RequiredBy: "yes",
			Description: "The actor-token issuers the daemon trusts, one for each Agent Substrate stack, each with its `url` and an optional `ca_file`, each named once: the daemon reads each issuer's keys by OIDC discovery and refuses a token that another issuer signed."},
		{Name: "token_routes", Default: "none: a block that names no routes is refused", RequiredBy: "yes",
			Description: "The HTTPS origins of the actor-token routes the egress gateway inspects, one for each audience and each origin its own: `launcher`, `model_gateway` and `cipher`. A process in an actor GETs `<origin>/v1/actor-token` with no credential, and the gateway puts the actor token for that route's audience into the request."},
		{Name: "egress", Default: "none: a block that names no hosts is refused", RequiredBy: "yes",
			Description: "The hosts an actor reaches, each `host` or `host:port` with a lowercase DNS name and port 443 where none is named, from which the daemon writes each actor's egress policy: no host is both passed through and inspected."},
		{Name: "operators", Default: "the daemon serves no operator route", RequiredBy: "no",
			Description: "The operator route beside the worker stream: `POST /v1/requests` with the actor owner's requests (suspend, resume, reach-resume, rescue, move and return) for the daemon's own actors, each admitted by a TokenReview and two SubjectAccessReviews, in `agent-session-control`, that name the actor's atespace; and a rescue's claim writer and copy pod."},
		{Name: "workloads", Default: "an actor gets no access to the cluster that runs it", RequiredBy: "no",
			Description: "Lets each issue actor's roles run the issue's test workloads in the cluster that runs the actors: the daemon writes one RoleBinding for each issue actor, writes `tcp` egress rules of at most 16 ports each for each Service of the issue's Jobs, and leaves out a Service whose rules do not fit in the 256 rules of a policy, routes the cluster's control plane through the egress gateway with the actor's token, and tells each role where the cluster is. How a role uses it: docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md."},
	}},
	{Path: actorsWorkloadsKey, Members: []member{
		{Name: "kubeconfig", Default: "the daemon's own in-cluster credentials", RequiredBy: "no",
			Description: "A clean absolute path to the kubeconfig of the cluster that runs the actors: the daemon writes and deletes each issue actor's RoleBinding there, and lists and watches the Jobs and Services of `namespace`."},
		{Name: "context", Default: "the kubeconfig's own current context", RequiredBy: "no",
			Description: "Which context of that kubeconfig the daemon uses; naming one requires `kubeconfig`."},
		{Name: "api_endpoint", Default: "none: a block that names no endpoint is refused", RequiredBy: "yes",
			Description: "The DNS-based endpoint of that cluster's control plane, `host` or `host:port` with a lowercase DNS name and port 443 where none is named: each actor's policy inspects it, and the egress gateway puts a Google access token of the actor, exchanged from its actor token, into the `Authorization` header of each request. A role's kubeconfig names it as `https://` and this endpoint."},
		{Name: "namespace", Default: "none: a block that names no namespace is refused", RequiredBy: "yes",
			Description: "The namespace where each issue actor runs its workloads and where the daemon writes its RoleBinding."},
		{Name: "role", Default: "none: a block that names no Role is refused", RequiredBy: "yes",
			Description: "The Role in `namespace` that each issue actor's RoleBinding grants to the actor's Kubernetes user."},
		{Name: "identity_pool", Default: "none: a block that names no pool is refused", RequiredBy: "yes",
			Description: "The workload identity pool that trusts the actor tokens, `projects/<project number>/locations/global/workloadIdentityPools/<pool>`: an actor's Kubernetes user is `principal://iam.googleapis.com/<identity_pool>/subject/<atespace>/<actor name>`."},
		{Name: "identity_provider", Default: "none: a block that names no provider is refused", RequiredBy: "yes",
			Description: "The ID of the pool's provider for the actor tokens: the actor token the gateway exchanges has the audience `https://iam.googleapis.com/<identity_pool>/providers/<identity_provider>`."},
		{Name: "ca_file", Default: "none: a block that names no file is refused", RequiredBy: "yes",
			Description: "The clean absolute path inside an actor, which its template provides, of the egress gateway's certificate authority bundle (`LEGION_WORKLOAD_CA_FILE`): a role's kubeconfig trusts it for `api_endpoint`."},
		{Name: "cluster_domain", Default: "`" + defaultClusterDomain + "`", RequiredBy: "no",
			Description: "The cluster's DNS domain: a role reaches the Service `<name>` of `namespace` at `<name>.<namespace>.svc.<cluster_domain>`."},
		{Name: "grants", Default: "an issue actor holds no role of the project's worker account", RequiredBy: "no",
			Description: "The roles of the project's worker account, by cluster, that each live issue actor also holds: for each role the daemon keeps one binding, `legion-<project>-actors.<kind>.<role>`, whose subjects are the Kubernetes users of the project's live issue actors. It adds an actor's user when the actor starts, removes it when the actor is deleted, and every five minutes sets the subjects to the live actors."},
	}},
	{Path: actorsGrantsKey, Members: []member{
		{Name: "cluster", Default: "none: an entry that names no cluster is refused", RequiredBy: "yes",
			Description: "A DNS label that names the cluster in the daemon's logs; each entry names its own."},
		{Name: "kubeconfig", Default: "the daemon's own in-cluster credentials", RequiredBy: "no",
			Description: "A clean absolute path to the kubeconfig of that cluster: the daemon writes the actors' bindings there."},
		{Name: "context", Default: "the kubeconfig's own current context", RequiredBy: "no",
			Description: "Which context of that kubeconfig the daemon uses; naming one requires `kubeconfig`."},
		{Name: "roles", Default: "none: an entry that names no role is refused", RequiredBy: "yes",
			Description: "The roles of that cluster, each with `kind` (`Role` or `ClusterRole`), `name` and, for a RoleBinding, `namespace`."},
	}},
	{Path: actorsGrantRolesKey, Members: []member{
		{Name: "namespace", Default: "none: the binding is a ClusterRoleBinding", RequiredBy: "no",
			Description: "The namespace of the RoleBinding; a `Role` needs one, and a `ClusterRole` with none is bound cluster-wide."},
		{Name: "kind", Default: "none: a role that names no kind is refused", RequiredBy: "yes",
			Description: "`Role` or `ClusterRole`."},
		{Name: "name", Default: "none: a role that names no name is refused", RequiredBy: "yes",
			Description: "The name of the role, a lowercase DNS name."},
	}},
	{Path: actorsIssuersKey, Members: []member{
		{Name: "url", Default: "none: an issuer that names no URL is refused", RequiredBy: "yes",
			Description: "The issuer's HTTPS origin exactly as the `iss` claim of its tokens names it: `https://<host>[:port]`, with no path, query or fragment."},
		{Name: "ca_file", Default: "the system's certificate authorities", RequiredBy: "no",
			Description: "A clean absolute path to a PEM bundle of the only certificate authorities trusted for this issuer's discovery document and keys."},
	}},
	{Path: actorsRoutesKey, Members: []member{
		{Name: "launcher", Default: "none: a block that names no launcher route is refused", RequiredBy: "yes",
			Description: "The origin of the route whose token an actor's launcher says hello with (`legion launcher --actor-token-url`): its audience is `https://` and `worker_stream_host`."},
		{Name: "model_gateway", Default: "none: a block that names no model gateway route is refused", RequiredBy: "yes",
			Description: "The origin of the route whose token an agent's model client presents to the model gateway: its audience is `" + ModelGatewayAudience + "`."},
		{Name: "cipher", Default: "none: a block that names no Cipher route is refused", RequiredBy: "yes",
			Description: "The origin of the route whose token PID 1 keeps fresh for Cipher: its audience is the HTTPS origin of `egress.cipher_api`."},
	}},
	{Path: actorsOpsKey, Members: []member{
		{Name: "kubeconfig", Default: "the daemon's own in-cluster credentials", RequiredBy: "no",
			Description: "A clean absolute path to the kubeconfig of the cluster that holds the Roles of `agent-session-control` and the namespace `actor-rescue`: the daemon makes each request's TokenReview and SubjectAccessReviews there, and a rescue's copy pod."},
		{Name: "context", Default: "the kubeconfig's own current context", RequiredBy: "no",
			Description: "Which context of that kubeconfig the daemon uses; naming one requires `kubeconfig`."},
		{Name: "claim_writer", Default: "none: a block that names no claim writer is refused", RequiredBy: "yes",
			Description: "The HTTPS origin of the actor claim writer, which issues the read-only claim of an actor's work volume for a rescue."},
		{Name: "claim_writer_ca_file", Default: "the system's certificate authorities", RequiredBy: "no",
			Description: "A clean absolute path to a PEM bundle of the only certificate authorities trusted for the claim writer."},
		{Name: "claim_token_file", Default: "none: a block that names no token file is refused", RequiredBy: "yes",
			Description: "A clean absolute path to the daemon's own service account token for the audience `actor-claim-writer`, a projected token that the kubelet renews: the daemon reads it at each claim."},
		{Name: "rescue_image", Default: "none: a block that names no image is refused", RequiredBy: "yes",
			Description: "The image of a rescue's copy pod, pinned by digest (`@sha256:…`): it runs `tar` over the actor's work volume, mounted read-only."},
		{Name: "rescue_placements", Default: "none: a block that names no worker class is refused", RequiredBy: "yes",
			Description: "Where a rescue's copy pod runs, by worker class, each class a DNS label with its `node_selector` and `tolerations`: the pod runs on a worker node of the class of the worker pool the actor last ran on, as the actor's record holds it from Agent Substrate's lifecycle answers, and carries exactly that class's node selector and tolerations. A pool is of the class of its own name, or else of the longest class whose name and a `-` begin its name; a rescue of an actor whose pool is of no class here is refused."},
	}},
	{Path: actorsPlacementsKey, Members: []member{
		{Name: "node_selector", Default: "none: a class that names no node selector is refused", RequiredBy: "yes",
			Description: "The node labels of the class's worker nodes, each a label key and its value, at least one: the rescue pod's node selector is exactly this."},
		{Name: "tolerations", Default: "none: a class that names no toleration is refused", RequiredBy: "yes",
			Description: "The tolerations of the taints of the class's worker nodes, at least one, each with its `key`, `operator`, `value` and `effect`: the rescue pod's tolerations are exactly these."},
	}},
	{Path: actorsTolerationsKey, Members: []member{
		{Name: "key", Default: "none: refused unset", RequiredBy: "yes",
			Description: "The taint's key."},
		{Name: "operator", Default: "none: refused unset", RequiredBy: "yes",
			Description: "`Equal`, the one operator accepted: the pod tolerates exactly the taint's key and value."},
		{Name: "value", Default: "none: refused unset", RequiredBy: "yes",
			Description: "The taint's value."},
		{Name: "effect", Default: "none: refused unset", RequiredBy: "yes",
			Description: "The taint's effect: `NoSchedule`, `PreferNoSchedule` or `NoExecute`."},
	}},
	{Path: actorsEgressKey, Members: []member{
		{Name: "envoy_wss", Default: "none: refused unset", RequiredBy: "yes",
			Description: "Envoy's WebSocket listener, which NATS reaches: passed through."},
		{Name: "envoy_listener", Default: "none: refused unset", RequiredBy: "yes",
			Description: "Envoy's HTTP listener: passed through."},
		{Name: "dispatch", Default: "none: refused unset", RequiredBy: "yes",
			Description: "Dispatch's API: passed through."},
		{Name: "cipher_api", Default: "none: refused unset", RequiredBy: "yes",
			Description: "Cipher's API: passed through, and its HTTPS origin is the audience of the Cipher token route."},
		{Name: "cipher_airlock", Default: "none: refused unset", RequiredBy: "yes",
			Description: "Cipher's airlock and its port: passed through, with no relay."},
		{Name: "session_store", Default: "none: refused unset", RequiredBy: "yes",
			Description: "The session store's pooler and its port, such as `pooler.internal:6432`: passed through, the client starting TLS at once."},
		{Name: "model_gateway", Default: "`" + defaultModelGatewayHost + "`", RequiredBy: "no",
			Description: "The model gateway: passed through."},
		{Name: "github", Default: "`" + defaultGitHubHost + "`", RequiredBy: "no",
			Description: "GitHub over HTTPS: passed through."},
		{Name: "google_apis", Default: "`[]`", RequiredBy: "no",
			Description: "Google API hosts, each a name under `googleapis.com`: inspected, the gateway putting the exchanged Google token into each request."},
		{Name: "build_endpoints", Default: "`[]`", RequiredBy: "no",
			Description: "The control-plane endpoints of the build clusters' Kubernetes APIs: inspected."},
		{Name: "grade_endpoints", Default: "`[]`", RequiredBy: "no",
			Description: "The control-plane endpoints of the grade clusters' Kubernetes APIs: inspected."},
	}},
	{Path: kubernetesKey, Members: []member{
		{Name: "namespace", Default: "none: a block that names no namespace is refused", RequiredBy: "yes",
			Description: "The namespace every pod, volume, Secret and Sandbox the daemon makes lives in."},
		{Name: "image", Default: "none: a block that names no image is refused", RequiredBy: "yes",
			Description: "The worker image every agent runs from, pinned by digest (`@sha256:…`) and never by a tag, which moves under a daemon that must know exactly what it probed."},
		{Name: "storage_class", Default: "none: a block that names no class is refused, the cluster having no default for the issue volumes", RequiredBy: "yes",
			Description: "The StorageClass each issue pod's own volume is provisioned from."},
		{Name: "issue_volume", Default: "`50Gi`", RequiredBy: "no",
			Description: "How large each issue pod's own volume is, the daemon-launched controller's pod included, as a Kubernetes quantity."},
		{Name: "tree_volume", Default: "", RequiredBy: "no",
			Description: "Removed: a volume is one issue's now rather than one tree's, so its size is `issue_volume`; the loader refuses a file that still sets it."},
		{Name: "kubeconfig", Default: "the daemon's own in-cluster credentials", RequiredBy: "no",
			Description: "The kubeconfig the daemon reaches the cluster with, as a path resolved against this file's directory."},
		{Name: "context", Default: "the kubeconfig's own current context", RequiredBy: "when the kubeconfig sets no current context",
			Description: "Which context of that kubeconfig the daemon uses; naming one requires `kubeconfig`."},
		{Name: "scheduling", Default: "a pod selects no node label and tolerates no taint, so it runs on any of the cluster's general nodes", RequiredBy: "no",
			Description: "Where the pods may run on the cluster's general nodes, which they share: the node labels they select, the taints they tolerate and their priority class, and nothing else but a microVM pod's ComputeClass label and toleration."},
		{Name: "resources", Default: "both pods take the daemon's own reservations", RequiredBy: "no",
			Description: "What each of the two pods the daemon builds reserves and is bounded by: `issue`, every issue pod's, and `controller`, the daemon-launched controller's."},
		{Name: "gateway", Default: "", RequiredBy: "no",
			Description: "Removed (LEGION-270): a pod's model route is the operator's own, which `pod` carries; the loader refuses a file that still sets it."},
		{Name: "pod", Default: "a pod carries only what Legion gives it", RequiredBy: "no",
			Description: "What the operator adds to every pod Legion runs, the image probe's included: its variables, volumes, mounts and ServiceAccount, the model route among them, since Legion holds none."},
		{Name: "session_store", Default: "none: a file that names no store is refused", RequiredBy: "yes",
			Description: "Where Oh My Pi keeps its conversation. Use `postgres` with a URL from the providers Secret or `cloudsql-iam` for Cloud SQL IAM. Config check and startup refuse `rds-iam` with Agent Sandbox. It requires the Agent Substrate runtime with a peer-admitted session proxy. A conversation on an issue pod's disk dies with the pod, so `pvc` and an omitted key are refused."},
		{Name: "capture_session_evidence", Default: "`false`", RequiredBy: "no",
			Description: "Off-production only. Keep the exact composed launch prompt and complete Oh My Pi turn-end records in the shared session PostgreSQL database. Requires `session_store: postgres` and the broker's `exchange_audience` to bind each write to the native session ID. Records may contain private prompt or transcript data. Leave this off in production."},
		{Name: "session_dsn_secret", Default: "none: `postgres` is refused without it", RequiredBy: "when `session_store` is `postgres`",
			Description: "The key of the providers Secret holding that database's `postgres://…` URL, which every pod mounts read-only."},
		{Name: "session_database", Default: "none", RequiredBy: "when `session_store` is `cloudsql-iam` or `rds-iam`",
			Description: "The connection settings for the session database's IAM login. The RDS settings are reserved for `rds-iam` on Agent Substrate with a peer-admitted session proxy."},
		{Name: "role_profiles", Default: "", RequiredBy: "no",
			Description: "Removed: an issue pod has one reservation, `resources.issue`, whose absent field takes the daemon's default; the loader refuses a file that still sets it."},
		{Name: "agent_secrets", Default: "no pod is enrolled with a secrets broker", RequiredBy: "no",
			Description: "The secrets broker every pod is enrolled with, and the daemon's own login to it."},
		{Name: "plugins", Default: "a relaunch installs the pair the release workflow linked into this binary", RequiredBy: "no",
			Description: "The exact pi-legion and pi-envoy pair a stale-plugin relaunch installs into a kept pod, in place of the image's own copies."},
		{Name: "repository_cache", Default: "every cache runs on the daemon's own sizes and intervals", RequiredBy: "no",
			Description: "The cache pod of each repository a live record names, which workspace-init uses to fill an issue pod's clone before GitHub supplies its delta."},
		{Name: "setup", Default: "a role starts its Oh My Pi with nothing run first", RequiredBy: "no",
			Description: "A command, as an argv, every role runs in its working directory with its own environment before each start of its Oh My Pi, which starts only once the command exits 0. It may install an Oh My Pi plugin marketplace from GitHub: such an install renames a directory in the role's home overlay, and gVisor's opaque mark on that directory stopped the pod's sandbox until legion-v19.18.1 mounted the overlay with `userxattr` (dispatch://INFRA-1262); a command that must stop no role skips the daemon-launched controller and exits 0 whatever step fails, as this short form does: `[/bin/sh, -c, '[ -z \"$LEGION_CONTROLLER\" ] || exit 0; cd ~ || exit 0; omp plugin marketplace remove <name> >/dev/null 2>&1; timeout 120 omp plugin marketplace add <owner>/<repo> && timeout 60 omp plugin install <plugin>@<name> --force && omp plugin enable <plugin>@<name> || echo \"skills install failed\" >&2; omp plugin marketplace remove <name> >/dev/null 2>&1; exit 0']`."},
		{Name: "skills_repository", Default: "", RequiredBy: "no",
			Description: "Removed: a role installs its skills with Oh My Pi's own commands in `setup`; the loader refuses a file that still sets it."},
		{Name: "test_postgres", Default: "`false`", RequiredBy: "no",
			Description: "Whether every issue pod's roles container serves its own PostgreSQL for the tests that need one."},
		{Name: "test_postgres_disk", Default: "the test database stays on the pod's counted disk, an emptyDir the pod's `ephemeral_storage` limit counts", RequiredBy: "no",
			Description: "The size, as a Kubernetes quantity of at least 4Gi, of a disk of its own on the issue volume's StorageClass that each issue pod keeps its test database on, which the pod's ephemeral-storage limit does not count; a smaller disk would never show the 2 GiB free under which the launcher resets the test database, so it is refused. It requires `test_postgres: true`, and a pod already running when it is set keeps its emptyDir until the pod is replaced."},
		{Name: "idle_release", Default: "", RequiredBy: "no",
			Description: "Retired: no pod is released for idle time, so an admitted issue keeps its pod until a person or the controller changes the issue's status; the loader accepts a file that still sets it, reads nothing from it and warns."},
		{Name: "memory_guard", Default: "the guard runs in every gVisor issue pod and in the gVisor controller's pod, at the defaults of `memory_guard.issue_pods` and `memory_guard.controller_pod`", RequiredBy: "no",
			Description: "The memory guard in the launcher of each gVisor issue pod and of the gVisor controller's pod, which near the container's memory limit ends with SIGKILL, of the processes that are neither Legion's own nor an agent's own, the process that grew the most over its last few reads, else the largest one it has read at most once in its last two readings near the limit, else the one that grew the most since the guard's first kill while the reading stays near the limit, else the largest, a fork that still runs its parent's program counted by what it holds over its parent, and, from halfway between its act share and the limit, every process that grew over its last few reads and, where one it may end is not new to its stay near the limit, every one new to it that holds memory of its own, each a kill of its own, and tells the role whose process it was, so the pod's agents keep their turns rather than ending with the whole container; in an issue pod it also ends a role's agent where it would otherwise give a rise up and that agent grew by the floor or more since the first scan of the pod's stay near the limit, and acts again after a give-up at each further rise of 1% of the limit; a microVM pod's launcher, an issue pod's or the controller's, runs the guest memory watch instead, whatever this block says."},
		{Name: "volume_trim", Default: "every issue pod's launcher sweeps its cache roots at 85% of the volume, toward 70%, deleting nothing modified in the last 15 minutes, and reads the volume every 60 seconds", RequiredBy: "no",
			Description: "The cache trimmer in each issue pod's launcher process: when it reads the volume, at which used fraction it sweeps the pod's four cache roots, of which `$TMPDIR` gives up only Go's own build trees, toward which fraction, and how old an entry must be to be deleted."},
		{Name: "sandbox", Default: "every issue pod and the controller's pod run in gVisor", RequiredBy: "no",
			Description: "The sandbox the project's issue pods and its controller's pod run in, gVisor or a GKE Sandbox microVM, the issues whose pods run in the other one for a canary, and where a microVM pod runs; the controller's pod follows `type` alone, and the repository cache pods and the image probe run in gVisor whatever it says."},
	}},
	{Path: kubernetesKey + ".scheduling", Members: []member{
		{Name: "node_selector", Default: "a pod selects no node label but a microVM pod's ComputeClass", RequiredBy: "no",
			Description: "The node labels every pod selects, as written, which may not name `legion.dev/pool`: Legion's pods share the cluster's general nodes, and that label would set them apart on nodes of their own."},
		{Name: "tolerations", Default: "a pod tolerates no taint, so a tainted pool needs its toleration named here", RequiredBy: "no",
			Description: "The node taints every pod tolerates, each a key, an operator and an effect."},
		{Name: "priority_class", Default: "a pod runs at the namespace's own default priority", RequiredBy: "no",
			Description: "The PriorityClass every pod carries, which decides what the scheduler preempts to place it."},
	}},
	{Path: kubernetesKey + ".scheduling.tolerations[]", Members: []member{
		{Name: "key", Default: "none: a toleration that names no key is refused", RequiredBy: "yes",
			Description: "The taint key this toleration is for."},
		{Name: "operator", Default: "none: a toleration that names no operator is refused", RequiredBy: "yes",
			Description: "How the taint is matched: `Equal`, which takes the `value` beside it, or `Exists`, which takes none."},
		{Name: "value", Default: "`Equal` matches the taint whose value is empty", RequiredBy: "no",
			Description: "The taint value matched under `Equal`; `Exists` refuses it, matching the key whatever its value."},
		{Name: "effect", Default: "none: a toleration that names no effect is refused", RequiredBy: "yes",
			Description: "The taint effect tolerated: `NoSchedule`, `NoExecute` or `PreferNoSchedule`."},
	}},
	{Path: kubernetesKey + ".resources.<POD>", Members: []member{
		{Name: "cpu", Default: podDefault("limit", defaultResources.Issue.CPU, defaultResources.Controller.CPU), RequiredBy: "no",
			Description: "The CPU limit every container of the pod carries, as a Kubernetes quantity."},
		{Name: "cpu_request", Default: "the pod's own `cpu`, which is what makes a pod that raises a limit alone Guaranteed", RequiredBy: "no",
			Description: "What the scheduler reserves of that CPU, at most the limit; below the limit the pod is Burstable rather than Guaranteed."},
		{Name: "memory", Default: podDefault("limit", defaultResources.Issue.Memory, defaultResources.Controller.Memory), RequiredBy: "no",
			Description: "The memory limit every container of the pod carries; under gVisor every process of the pod draws on this one number, so the pod's whole peak must fit it."},
		{Name: "memory_request", Default: "the pod's own `memory`, which is what makes a pod that raises a limit alone Guaranteed", RequiredBy: "no",
			Description: "What the scheduler reserves of that memory, at most the limit; below the limit the pod is Burstable rather than Guaranteed."},
		{Name: "ephemeral_storage", Default: podDefault("limit", defaultResources.Issue.EphemeralStorage, defaultResources.Controller.EphemeralStorage), RequiredBy: "no",
			Description: "The pod's bound on the node's own disk — the image's content and each role's home and `/tmp`, the issue volume being its own — past which that pod alone is evicted."},
		{Name: "ephemeral_storage_request", Default: podDefault("request", defaultResources.Issue.EphemeralStorageRequest, defaultResources.Controller.EphemeralStorageRequest), RequiredBy: "no",
			Description: "What the scheduler reserves of that disk; an operator who knows the root volume raises it so no pod is placed where a full node could not hold it."},
		{Name: "requests", Default: "", RequiredBy: "no",
			Description: "Removed: a reservation is its `cpu` and `memory` limits, with `cpu_request` and `memory_request` below them where set; the loader refuses a file that still sets it."},
		{Name: "limits", Default: "", RequiredBy: "no",
			Description: "Removed: a reservation's limits are its own `cpu` and `memory`; the loader refuses a file that still sets it."},
	}},
	{Path: kubernetesKey + ".repository_cache", Members: []member{
		{Name: "volume", Default: "`20Gi`", RequiredBy: "no",
			Description: "How large the cache pod's own volume is, which holds the repository's bare clone, as a Kubernetes quantity."},
		{Name: "refresh_minutes", Default: "`10`", RequiredBy: "no",
			Description: "The least time between two of the cache's fetches from GitHub, in whole minutes: a push notice or an issue pod's tip starts a fetch no sooner than this after the last one began, an hourly backstop fetches when neither comes, and the cache publishes to its bucket and checks its history this often between fetches."},
		{Name: "retain_hours", Default: "`168`", RequiredBy: "no",
			Description: "How long a cache outlives the last live record that names its repository before the orphan sweep deletes it with its volume and its Secret, in whole hours; a live record or a launch that names the repository again before that keeps its cache."},
		{Name: "resources", Default: "the cache's container takes the daemon's own reservation", RequiredBy: "no",
			Description: "What the cache pod's one container reserves and is bounded by, in a pod reservation's own six fields."},
		{Name: "bucket", Default: "no bucket: an issue pod's clone comes from the cache's `/tar` alone", RequiredBy: "when `service_account` is set",
			Description: "A Cloud Storage bucket name or an Amazon S3 bucket in the form `s3://<bucket>`. Cache pods give provision time-limited signed addresses for packs, with `/tar` as the fallback. Set the bucket and `service_account` together."},
		{Name: "service_account", Default: "the cache pods run as `pod.service_account`, as every issue pod does", RequiredBy: "when `bucket` is set",
			Description: "The Kubernetes ServiceAccount the cache pods alone run as, the one the bucket's grant goes to; it must differ from the account the issue pods run as (`pod.service_account`, or `default` while that is unset), so no issue pod holds a grant on the bucket, and from `pod.controller_service_account` where that is set, so the controller's pod holds none either."},
	}},
	{Path: kubernetesKey + ".repository_cache.resources", Members: []member{
		{Name: "cpu", Default: "`1`", RequiredBy: "no",
			Description: "The CPU limit the cache's container carries, as a Kubernetes quantity."},
		{Name: "cpu_request", Default: "the cache's own `cpu`, so a raised limit is requested in full", RequiredBy: "no",
			Description: "What the scheduler reserves of that CPU, at most the limit."},
		{Name: "memory", Default: "`4Gi`", RequiredBy: "no",
			Description: "The memory limit the cache's container carries, which its daily `git repack -a -d` of a large repository wants."},
		{Name: "memory_request", Default: "the cache's own `memory`, so a raised limit is requested in full", RequiredBy: "no",
			Description: "What the scheduler reserves of that memory, at most the limit."},
		{Name: "ephemeral_storage", Default: "`2Gi`", RequiredBy: "no",
			Description: "The cache pod's bound on the node's own disk, the bare clone living on the cache's volume rather than there."},
		{Name: "ephemeral_storage_request", Default: "`1Gi`", RequiredBy: "no",
			Description: "What the scheduler reserves of that disk, at most the limit."},
	}},
	{Path: sessionDatabaseKey, Members: []member{
		{Name: "instance", Default: "none", RequiredBy: "when `session_store` is `cloudsql-iam`",
			Description: "The Cloud SQL instance's connection name, `project:region:instance`, or `domain:project:region:instance` for a domain-scoped project, which each pod's session proxy dials."},
		{Name: "name", Default: "none: the block is refused without it", RequiredBy: "yes",
			Description: "The database holding Oh My Pi's session tables."},
		{Name: "user", Default: "none: the block is refused without it", RequiredBy: "yes",
			Description: "The IAM login for the session database."},
		{Name: "impersonate_service_account", Default: "each pod signs in as itself", RequiredBy: "no",
			Description: "The email of the Google service account that each pod's session proxy impersonates and signs in as, with the pod's own credentials or, where `writer_audience` is set, with the launcher's writer token; `user` must then be that account's IAM login, its email without `.gserviceaccount.com`."},
		{Name: "writer_audience", Default: "the session proxy signs in with the pod's own credentials", RequiredBy: "no",
			Description: "The audience of a projected ServiceAccount token that only each pod's launcher reads, which is a workload identity provider's full resource name, " + ompsessions.WriterAudienceForm + "; the session proxy exchanges that token at Google's security token service and impersonates `impersonate_service_account` with it in place of the pod's own credentials, so `impersonate_service_account` is required with it, and it must differ, in both its own form and its `https:` form, from `agent_secrets.audience` and `agent_secrets.exchange_audience`, whose tokens every role of a pod reads, and from the audience of every projected `service_account_token` of `pod.volumes`, mounted or not, since every pod carries the operator's pod volumes and a `volume_mounts` entry shows one to every role of the pod."},
		{Name: "host", Default: "none", RequiredBy: "when `session_store` is `rds-iam`",
			Description: "The native Amazon RDS endpoint used for TLS hostname verification and IAM token signing."},
		{Name: "port", Default: "none", RequiredBy: "when `session_store` is `rds-iam`",
			Description: "The PostgreSQL port on the Amazon RDS endpoint."},
		{Name: "region", Default: "none", RequiredBy: "when `session_store` is `rds-iam`",
			Description: "The AWS region of the Amazon RDS endpoint."},
		{Name: "ca_file", Default: "none", RequiredBy: "when `session_store` is `rds-iam`",
			Description: "The absolute path to the trusted Amazon RDS CA bundle in the process that connects to the database."},
	}},
	{Path: podKey, Members: []member{
		{Name: "env", Default: "a pod's Oh My Pi is told only what the runtime tells it", RequiredBy: "no",
			Description: "Plain variables every pod carries — the model route's `PI_CONFIG_FILES` and endpoint settings among them — which outrank a repository's own `.env`; a credential-shaped name is refused, and `provider_keys` is where a credential goes."},
		{Name: "volumes", Default: "a pod mounts only the volumes Legion gives it", RequiredBy: "no",
			Description: "The volumes every pod carries, each named once and with exactly one source: a Secret, a ConfigMap, a projected volume, a PersistentVolumeClaim of the namespace, or an NFS export the nodes reach."},
		{Name: "volume_mounts", Default: "a volume this block declares is mounted nowhere", RequiredBy: "no",
			Description: "Where each of those volumes is mounted in every pod, read-only unless the mount says otherwise."},
		{Name: "service_account", Default: "the namespace's `default` ServiceAccount", RequiredBy: "no",
			Description: "The ServiceAccount the agents' pods run as; it needs no permission of its own, and its projected token can be the model route's credential."},
		{Name: "controller_service_account", Default: "the controller's pod runs as `service_account`", RequiredBy: "no",
			Description: "The ServiceAccount the daemon-launched controller's pod runs as in place of `service_account`, so that pod presents a cloud identity of its own; only `controller: daemon` may set it, since `controller: operator` launches no controller pod."},
	}},
	{Path: podKey + ".volumes[]", Members: []member{
		{Name: "name", Default: "none: a volume that names no name is refused", RequiredBy: "yes",
			Description: "The volume's name, which a `volume_mounts` entry mounts it by and which no other volume of the block carries."},
		{Name: "secret", Default: "the volume's content comes from one of the other four sources", RequiredBy: "when the volume names none of `config_map`, `projected`, `persistent_volume_claim` and `nfs`: a volume has exactly one source",
			Description: "A Secret of the daemon's namespace as the volume's content, with the keys it projects and the mode of every file."},
		{Name: "config_map", Default: "the volume's content comes from one of the other four sources", RequiredBy: "when the volume names none of `secret`, `projected`, `persistent_volume_claim` and `nfs`: a volume has exactly one source",
			Description: "A ConfigMap of the daemon's namespace as the volume's content, with the keys it projects and the mode of every file."},
		{Name: "projected", Default: "the volume's content comes from one of the other four sources", RequiredBy: "when the volume names none of `secret`, `config_map`, `persistent_volume_claim` and `nfs`: a volume has exactly one source",
			Description: "Several sources projected into the one volume: ServiceAccount tokens, Secrets and ConfigMaps together."},
		{Name: "persistent_volume_claim", Default: "the volume's content comes from one of the other four sources", RequiredBy: "when the volume names none of `secret`, `config_map`, `projected` and `nfs`: a volume has exactly one source",
			Description: "An existing share as the volume's content, through a PersistentVolumeClaim the operator made in the daemon's namespace; one volume names a claim, never two."},
		{Name: "nfs", Default: "the volume's content comes from one of the other four sources", RequiredBy: "when the volume names none of `secret`, `config_map`, `projected` and `persistent_volume_claim`: a volume has exactly one source",
			Description: "An NFS export the nodes reach as the volume's content, mounted by the node's own NFS client."},
	}},
	{Path: podKey + ".volumes[].secret", Members: []member{
		{Name: "name", Default: "none: a source that names no object is refused", RequiredBy: "yes",
			Description: "The Secret of the daemon's namespace this volume holds, which must exist with every key the volume asks of it, or the image probe refuses the boot naming it."},
		{Name: "items", Default: "every key of that Secret becomes a file of its own name", RequiredBy: "no",
			Description: "The keys of that Secret the volume projects, each with the file it becomes."},
		{Name: "default_mode", Default: "Kubernetes' own `0644`, which every user in the pod can read", RequiredBy: "no",
			Description: "The mode of every file this source projects, in octal digits after a leading `0` or `0o` and from 0 to 0777; a mode written in decimal is refused, since `440` would be 0670."},
	}},
	{Path: podKey + ".volumes[].secret.items[]", Members: []member{
		{Name: "key", Default: "none: an item that names no key is refused", RequiredBy: "yes",
			Description: "The key of that Secret or ConfigMap this item projects."},
		{Name: "path", Default: "none: an item that names no path is refused", RequiredBy: "yes",
			Description: "The file that key becomes, under the volume's own root."},
	}},
	{Path: podKey + ".volumes[].config_map", Members: []member{
		{Name: "name", Default: "none: a source that names no object is refused", RequiredBy: "yes",
			Description: "The ConfigMap of the daemon's namespace this volume holds, which must exist with every key the volume asks of it, or the image probe refuses the boot naming it."},
		{Name: "items", Default: "every key of that ConfigMap becomes a file of its own name", RequiredBy: "no",
			Description: "The keys of that ConfigMap the volume projects, each with the file it becomes; the item's own lines are the `secret.items[]` ones, which the items of every Secret and ConfigMap source are read against."},
		{Name: "default_mode", Default: "Kubernetes' own `0644`, which every user in the pod can read", RequiredBy: "no",
			Description: "The mode of every file this source projects, in octal digits after a leading `0` or `0o` and from 0 to 0777; a mode written in decimal is refused, since `440` would be 0670."},
	}},
	{Path: podKey + ".volumes[].persistent_volume_claim", Members: []member{
		{Name: "name", Default: "none: a claim source that names no claim is refused", RequiredBy: "yes",
			Description: "The PersistentVolumeClaim of the daemon's namespace the pods mount, by the name Kubernetes holds it under; whether a pod writes the share is its `volume_mounts` entry's `read_only`."},
	}},
	{Path: podKey + ".volumes[].nfs", Members: []member{
		{Name: "server", Default: "none: an NFS source that names no server is refused", RequiredBy: "yes",
			Description: "The NFS server the nodes mount from, an IP address or an ASCII DNS name with no scheme, port, path or brackets, and neither the node itself nor the unspecified address."},
		{Name: "path", Default: "none: an NFS source that names no export is refused", RequiredBy: "yes",
			Description: "The export on that server, as a clean absolute path."},
	}},
	{Path: podKey + ".volumes[].projected", Members: []member{
		{Name: "sources", Default: "none: a projected volume with no source is refused", RequiredBy: "yes",
			Description: "What is projected into the one volume, at least one source and each exactly one of a ServiceAccount token, a Secret and a ConfigMap."},
	}},
	{Path: podKey + ".volumes[].projected.sources[]", Members: []member{
		{Name: "service_account_token", Default: "the source's content comes from a `secret` or a `config_map` instead", RequiredBy: "when the source names neither `secret` nor `config_map`: a source projects exactly one thing",
			Description: "A token of the pods' own ServiceAccount, written into the volume for the audience and lifetime this source names."},
		{Name: "secret", Default: "the source's content comes from a `service_account_token` or a `config_map` instead", RequiredBy: "when the source names neither `service_account_token` nor `config_map`: a source projects exactly one thing",
			Description: "A Secret of the daemon's namespace projected into the volume, with the keys it projects; the mode is the whole volume's, so no source of one sets `default_mode`."},
		{Name: "config_map", Default: "the source's content comes from a `service_account_token` or a `secret` instead", RequiredBy: "when the source names neither `service_account_token` nor `secret`: a source projects exactly one thing",
			Description: "A ConfigMap of the daemon's namespace projected into the volume, with the keys it projects; the mode is the whole volume's, so no source of one sets `default_mode`."},
	}},
	{Path: podKey + ".volumes[].projected.sources[].secret", Members: []member{
		{Name: "name", Default: "none: a source that names no object is refused", RequiredBy: "yes",
			Description: "The Secret of the daemon's namespace this source projects, which must exist with every key the volume asks of it."},
		{Name: "items", Default: "every key of that Secret becomes a file of its own name", RequiredBy: "no",
			Description: "The keys of that Secret the volume projects, each with the file it becomes; the item's own lines are the `secret.items[]` ones, which the items of every Secret and ConfigMap source are read against."},
	}},
	{Path: podKey + ".volumes[].projected.sources[].config_map", Members: []member{
		{Name: "name", Default: "none: a source that names no object is refused", RequiredBy: "yes",
			Description: "The ConfigMap of the daemon's namespace this source projects, which must exist with every key the volume asks of it."},
		{Name: "items", Default: "every key of that ConfigMap becomes a file of its own name", RequiredBy: "no",
			Description: "The keys of that ConfigMap the volume projects, each with the file it becomes; the item's own lines are the `secret.items[]` ones, which the items of every Secret and ConfigMap source are read against."},
	}},
	{Path: podKey + ".volumes[].projected.sources[].service_account_token", Members: []member{
		{Name: "audience", Default: "the API server's own audience, which the daemon's own API accepts", RequiredBy: "no",
			Description: "The audience this token is issued for, which the service reading it checks; it may not still hold a `${…}` placeholder, since nothing in Legion expands one and every call made with such a token would be refused."},
		{Name: "expiration_seconds", Default: "the API server's own lifetime for a projected token, an hour", RequiredBy: "no",
			Description: "How long each token lives before the kubelet replaces it in place, and never under 600 seconds, which is the shortest the API server issues."},
		{Name: "path", Default: "none: a token projection that names no path is refused", RequiredBy: "yes",
			Description: "The file the token is written to, under the volume's own root."},
	}},
	{Path: podKey + ".volume_mounts[]", Members: []member{
		{Name: "volume", Default: "none: a mount that names no volume is refused", RequiredBy: "yes",
			Description: "Which `volumes` entry this mount carries into every pod, by its name."},
		{Name: "mount_path", Default: "none: a mount that names no path is refused", RequiredBy: "yes",
			Description: "Where that volume is mounted in every pod, as a clean absolute path no other mount of the operator's takes."},
		{Name: "sub_path", Default: "the whole volume is mounted there", RequiredBy: "no",
			Description: "The one file or directory of the volume mounted at that path, as a path inside the volume; a file mounted this way is never refreshed in a running pod, so a changed file reaches a role once its pod is replaced."},
		{Name: "read_only", Default: "`true`", RequiredBy: "no",
			Description: "Whether the pod may only read what is mounted; a share no mount of it writes is read-only at its source as well, so the node mounts an export `-o ro` and the kubelet changes no ownership on it."},
	}},
	{Path: agentSecretsKey, Members: []member{
		{Name: "url", Default: "none: a block that names no broker is refused", RequiredBy: "yes",
			Description: "The secrets broker every pod is enrolled with, as an absolute URL with no path, query, fragment or user, and `https` unless its host is a loopback address."},
		{Name: "token_file", Default: "none: a block that names no token file is refused", RequiredBy: "yes",
			Description: "The absolute path the daemon's own projected ServiceAccount token for the broker's audience is mounted at; the daemon logs in with it at every start and keeps logging in, and the broker's `BROKER_SERVICE_LOGINS` names that account."},
		{Name: "operator", Default: "", RequiredBy: "no",
			Description: "Removed: the daemon logs in with its own ServiceAccount token, which no person approves, so the block names no approver; the loader refuses a file that still sets it."},
		{Name: "audience", Default: "`" + DefaultAgentSecretsAudience + "`", RequiredBy: "no",
			Description: "The audience of the projected token the daemon presents to the broker."},
		{Name: "token_expiry_seconds", Default: "`3600`", RequiredBy: "no",
			Description: "How long a worker's broker token lives, between 600 and 3600 seconds, the API server issuing none under 600."},
		{Name: "launcher_service", Default: "`" + DefaultLauncherService + "`", RequiredBy: "no",
			Description: "The broker service the daemon's token login names, which must be the service the broker's `BROKER_SERVICE_LOGINS` gives the daemon's ServiceAccount: 1 to 64 lowercase letters, digits and hyphens, starting and ending with a letter or digit, since the login also sends it as a host name, which the broker refuses otherwise. The broker lets that login enroll a pod whose account `BROKER_SERVICES` binds to another service only where its `BROKER_SERVICE_ENROLLERS` lists this service for that one. A daemon release before this key refuses a file that sets it."},
		{Name: "exchange_audience", Default: "no pod carries an identity the broker's exchange trades", RequiredBy: "no",
			Description: "The audience of a second projected token each enrolled pod carries for an hour at a time, which each role of such a pod is told of as `AGENT_SECRETS_MACHINE_IDENTITY=kubernetes` and `AGENT_SECRETS_MACHINE_TOKEN_FILE`, so the pod's sessions trade it at the broker's exchange (`BROKER_EXCHANGE_K8S_AUDIENCE`) for a broker token of their own; never `audience` itself, and never `runtime.kubernetes.sandbox.microvm.metadata.workload_pool` while that `metadata` is set and an issue pod runs in a microVM. A pod's own trade waits for three changes of plan E, and this release holds all three: in its daemon and its worker image, t-e-53, which makes a role trade with its own key, and t-e-39, which has the daemon choose each Oh My Pi role's session id rather than take its agent's report; and in its broker, t-e-41, which binds each session name registered at `POST /v1/oauth/exchange/pod-sessions` to the daemon that registered it, since before it any `BROKER_SERVICE_LOGINS` account can register a pod, its own daemon's among them, for another claim's session. Set `exchange_audience` only once your daemon, its worker image and its broker run this release or a later one, and only once the broker's `BROKER_POD_REGISTRARS` pairs the daemon's login account with its pods' account, since a broker with that list unset refuses every registration. The worker image must also carry an Oh My Pi that takes `--session-id`, which each new Oh My Pi role of a pod carrying the token starts with: the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261117-074351 take it, the Oh My Pi this release pins among them. While the key is set, the boot refuses a worker image whose Oh My Pi does not take the flag. The daemon already holds each session id to the claim of its project that first recorded it (t-e-54) and registers no session another of its claims holds."},
	}},
	{Path: pluginsKey, Members: []member{
		{Name: "pi_legion", Default: "the pair the release workflow linked into this binary, which `legion version`'s second line names", RequiredBy: "when `pi_envoy` is set: a relaunch installs the pair together or not at all",
			Description: "The exact `@sjawhar/pi-legion` a stale-plugin relaunch installs into a kept pod, as an exact version, an absolute tarball path or an http(s) URL the pod can read, never a dist-tag or a range."},
		{Name: "pi_envoy", Default: "the pair the release workflow linked into this binary, which `legion version`'s second line names", RequiredBy: "when `pi_legion` is set: a relaunch installs the pair together or not at all",
			Description: "The exact `@sjawhar/pi-envoy` that relaunch installs beside it, in the same three forms."},
	}},
	{Path: kubernetesKey + ".volume_trim", Members: []member{
		{Name: "enabled", Default: "`true`", RequiredBy: "no",
			Description: "Whether the daemon hands each issue pod's launcher the trimmer's settings; `false` hands it none, and its trimmer then reads and deletes nothing."},
		{Name: "high_percent", Default: "`85`", RequiredBy: "no",
			Description: "The used fraction of the issue volume, as `df` computes it, at or above which the trimmer sweeps, a whole percentage from 1 to 99."},
		{Name: "low_percent", Default: "`70`", RequiredBy: "no",
			Description: "The used fraction the sweep stops deleting at, if nothing stops it sooner, a whole percentage that must be below `high_percent`, which the loader refuses otherwise."},
		{Name: "min_age_minutes", Default: "`15`", RequiredBy: "no",
			Description: "How long nothing in an entry may have been modified before the sweep may delete it, an hour more in the Go build cache, as Go's own trim judges it; at most a week."},
		{Name: "interval_seconds", Default: "`60`", RequiredBy: "no",
			Description: "How often the trimmer reads the volume, at most an hour; `0` is refused."},
	}},
	{Path: callerRecordsKey, Members: []member{
		{Name: "issuer", Default: "none: a block that names no issuer is refused", RequiredBy: "yes",
			Description: "The exact `iss` of the projected ServiceAccount tokens of the project's pods, an https URL that the deployment sets, such as `https://container.googleapis.com/v1/projects/<project>/locations/<region>/clusters/<cluster>` for a GKE cluster; the daemon does not derive it. An entry whose issuer differs from the token's `iss` counts for nothing."},
		{Name: "kubeconfig", Default: "the daemon's own in-cluster credentials, since the daemon runs in the cluster where the gateway reads the record, whatever cluster `runtime.kubernetes.kubeconfig` names for the pods", RequiredBy: "no",
			Description: "The kubeconfig that reaches the record's cluster, as a path resolved against this file's directory; the daemon refuses an `exec` user, because client-go does not end its credential command when a request ends, and an `auth-provider` user, because client-go does not make an `auth-provider` plugin end its work when a request ends."},
		{Name: "context", Default: "the kubeconfig's own current context", RequiredBy: "when the kubeconfig sets no current context",
			Description: "Which context of that kubeconfig reaches the record; naming one requires `kubeconfig`."},
	}},
	{Path: kubernetesKey + ".memory_guard", Members: []member{
		{Name: "issue_pods", Default: "the guard on, at the defaults of each of its members", RequiredBy: "no",
			Description: "The guard's settings for every issue pod; a launcher reads them on the daemon's answer to each hello, so a change reaches running pods with no pod replaced."},
		{Name: "controller_pod", Default: "the guard on, at the defaults of each of its members", RequiredBy: "no",
			Description: "The guard's settings for the project controller's pod under `controller: daemon` in gVisor, whose launcher runs it as PID 1 of the pod's one container; it reads them on the daemon's answer to each hello, as an issue pod's launcher does, so a change reaches the running pod with no pod replaced; a microVM controller pod's launcher runs the guest memory watch instead, whatever this says."},
	}},
	{Path: kubernetesKey + ".memory_guard.issue_pods", Members: []member{
		{Name: "enabled", Default: "`true`", RequiredBy: "no",
			Description: "Whether the guard runs in gVisor issue pods; `false` turns it off at each launcher's next hello, and until that answer a launcher runs it at the settings it last took, or at the defaults where it has taken none; a microVM issue pod's launcher runs the guest memory watch instead, whatever this says."},
		{Name: "act_percent", Default: "`75`", RequiredBy: "no",
			Description: "The share of the container's memory limit, from 50 to 90, at which the pod's anonymous memory makes the guard end, of the processes it may end, the process that grew the most over its last few reads, else the largest one it has read at most once in its last two readings near the limit, else the one that grew the most since the guard's first kill while the reading stays near the limit, else the largest, a fork that still runs its parent's program counted by what it holds over its parent; it reads their sizes from 10% of the limit below it (65% at 75); it defaults to 75, below every kill point read in INFRA's gVisor issue pods, five of which ended a pod whose last reading was 85.24% to 89.65% of the limit, where the controller pod's defaults to 85, and a project whose pods lose more room at 75 than they need can set its own; where it is not set, the daemon sends 75 only to a launcher whose hello says that its guard acts again after a give-up, and 85 to every other issue pod launcher, one of an earlier image, whose guard reads nothing after a give-up while the reading stays at or above the mark; a value set here is sent to every issue pod launcher; it also sets the urgent share, halfway from it to the limit (87.5% at 75), at or above which the guard ends at one reading every process that grew over its last few reads and, where a process it may end is not new to its stay near the limit, every one new to it that holds memory of its own; the highest is 90, so that the urgent share stays at most 95%, below the kill point measured at 4 GiB."},
		{Name: "floor_percent", Default: "`10`", RequiredBy: "no",
			Description: "The share of the limit, from 1 to 50, that the processes the guard may end must hold between them before it ends one; below it the guard ends nothing and logs that it stopped."},
		{Name: "wait_seconds", Default: "`5`", RequiredBy: "no",
			Description: "The longest the guard waits, from 1 to 60 seconds, after the kills of a reading for the killed processes to exit; from their exit, or from the end of the wait where one has not exited, the guard ends the next process at a reading still at the mark where the reading has fallen since the kills or a process it may end has grown since them, and it stops for that rise once the wait has passed with neither."},
		{Name: "interval_milliseconds", Default: "`100`", RequiredBy: "no",
			Description: "How often, from 50 to 5000 milliseconds, the guard reads the pod's anonymous memory and the container's limit; far below `act_percent` it waits longer between two reads, up to 1 second."},
	}},
	{Path: kubernetesKey + ".memory_guard.controller_pod", Members: []member{
		{Name: "enabled", Default: "`true`", RequiredBy: "no",
			Description: "Whether the guard runs in the launcher that is PID 1 of the project controller's pod under `controller: daemon` in gVisor; `false` turns it off at that launcher's next hello, and until that answer the launcher runs it at the settings it last took, or at the defaults where it has taken none; a microVM controller pod's launcher runs the guest memory watch instead, whatever this says."},
		{Name: "act_percent", Default: "`85`", RequiredBy: "no",
			Description: "The share of the controller's container's memory limit, from 50 to 90, at which the pod's anonymous memory makes the guard end, of the processes it may end, the process that grew the most over its last few reads, else the largest one it has read at most once in its last two readings near the limit, else the one that grew the most since the guard's first kill while the reading stays near the limit, else the largest, a fork that still runs its parent's program counted by what it holds over its parent; it defaults to 85, where an issue pod's defaults to 75, and the controller pod's guard starts at 85 before the daemon's first answer in either of the launcher's forms; it also sets the urgent share, halfway from it to the limit (92.5% at 85), at or above which the guard ends at one reading every process that grew over its last few reads and, where a process it may end is not new to its stay near the limit, every one new to it that holds memory of its own; the highest is 90, so that the urgent share stays at most 95%, below the kill point measured at 4 GiB."},
		{Name: "floor_percent", Default: "`10`", RequiredBy: "no",
			Description: "The share of the controller's container's limit, from 1 to 50, that the processes the guard may end must hold between them before it ends one; below it the guard ends nothing and logs that it stopped."},
		{Name: "wait_seconds", Default: "`1`", RequiredBy: "no",
			Description: "The longest the controller's pod's guard waits, from 1 to 60 seconds, after the kills of a reading for the killed processes to exit; from their exit, or from the end of the wait where one has not exited, the guard ends the next process at a reading still at the mark where the reading has fallen since the kills or a process it may end has grown since them, and it stops for that rise once the wait has passed with neither."},
		{Name: "interval_milliseconds", Default: "`100`", RequiredBy: "no",
			Description: "How often, from 50 to 5000 milliseconds, the controller's pod's guard reads the pod's anonymous memory and the container's limit; far below `act_percent` it waits longer between two reads, up to 1 second."},
	}},
	{Path: answersKey, Members: []member{
		{Name: "routes_file", Default: "none: a block that names a provider and no routes file is refused", RequiredBy: "when `providers` names a provider",
			Description: "The Oh My Pi model-routes file (`models.yml`) the deployment's agents read, a relative path resolved against this file's directory and an absolute one kept as written. The loader reads it, `legion config check` included, for the names of its providers, the keys of its top-level `providers` mapping, and refuses a file it cannot read or parse or that holds no such mapping; no other daemon code reads it yet."},
		{Name: "providers", Default: "none: the answer loop is then off, as with no `answers`, and the loader warns", RequiredBy: "when the answer loop is to run: it names each model provider the loop may call",
			Description: "The model providers the loop may call, each keyed by the name `routes_file` gives it, whatever API it uses (`anthropic-messages`, `openai-responses`, `openai-completions`), with the endpoint it is called at and its key; a provider of the routes file with no entry here is one the loop does not call, and a key the routes file does not name is refused."},
		{Name: "prices", Default: "none: a block that names a provider and prices no model is refused", RequiredBy: "when `providers` names a provider",
			Description: "The USD price per million tokens of each model the loop may answer on, by the id its conversation names (`<provider>/<model>`), at least one and each a model of a provider `providers` names; a conversation on a model with no price is not answered on (`no_price`)."},
		{Name: "conversation_store", Default: "none: under `runtime: kubernetes` the answer loop is then off, as with no `answers`, and the loader warns", RequiredBy: "when runtime is kubernetes and the answer loop is to run: it names the daemon's own connection to the session database, which the loop reads the conversations through",
			Description: "The daemon's own way into the database the conversations live in: `dsn_file` under `runtime.kubernetes.session_store: postgres` and `user` under `cloudsql-iam`, each store refusing the key it does not use; `runtime: tmux` refuses the block."},
		{Name: "bounds", Default: "every bound at its own default", RequiredBy: "no",
			Description: "The loop's limits: per answer its time, its model calls and each call's output tokens; per `gh` or `dispatch` call its time and how much of its output the model reads; the calls of each tool per answer; conversations answered at once; and USD the project spends a UTC day."},
		{Name: "web_search", Default: "none: the loop offers no `web_search` tool", RequiredBy: "no",
			Description: "The loop's `web_search` tool: one web search per call, which the daemon runs as one Anthropic Messages call on `model` with Anthropic's web search tool, at most 3 per answer, each call's cost its tokens at `model`'s `prices` entry plus its searches times `price_per_search`; offered only where `providers` names `anthropic`. This release's loader reads and checks the block, and no daemon code reads it yet."},
	}},
	{Path: webSearchKey, Members: []member{
		{Name: "model", Default: "none: a block that names no model is refused", RequiredBy: "yes",
			Description: "The model each search runs on, `anthropic/<model>` as `prices` names it; a model of another provider is refused, and where `providers` names `anthropic` so is one `prices` does not price, since a search call's tokens are priced there."},
		{Name: "price_per_search", Default: "none: a block that names no price per search is refused", RequiredBy: "yes",
			Description: "USD per web search the provider runs, a plain non-negative number and not per million tokens; a search that answers an error is not charged. The daemon's own sum is a search's cost, since a gateway's cost header (LiteLLM's `x-litellm-response-cost`) does not count the search fee."},
	}},
	{Path: answersKey + ".providers.<PROVIDER>", Members: []member{
		{Name: "base_url", Default: "none: a provider that names no base URL is refused", RequiredBy: "yes",
			Description: "The provider's API endpoint, an `http` or `https` URL, from which the loop takes every call's base and never from its environment."},
		{Name: "api_key_file", Default: "the key comes from `api_key_command`", RequiredBy: "when the provider names no `api_key_command`: a provider carries exactly one key",
			Description: "A file holding the provider's key, a relative path resolved against this file's directory, and against the working directory too where this file was named by a relative path, and an absolute one kept as written. For an answer, Oh My Pi reads it at the answer's first model call and again after a 401, from an empty directory of the answer engine's own; for `web_search`, the daemon reads it again on each search, so a rotated key is the one the next search carries. Neither boot nor `legion config check` reads it, and no refusal or log line carries the key."},
		{Name: "api_key_command", Default: "the key comes from `api_key_file`", RequiredBy: "when the provider names no `api_key_file`: a provider carries exactly one key",
			Description: "A shell command that prints the provider's key. For an answer, Oh My Pi runs it at the answer's first model call and again after a 401, under Oh My Pi's own environment in an empty directory of the answer engine's own, so the command names its program and its files by absolute path and takes its inputs as arguments; for `web_search`, the daemon runs it again on each search, under `sh` with the daemon's environment less its NATS seeds, so a short-lived token it mints is the one the next search carries. Neither boot nor `legion config check` runs it."},
	}},
	{Path: answersKey + ".prices.<MODEL>", Members: []member{
		{Name: "input", Default: "none: a model priced without it is refused, since a price left out would be a cost `bounds.daily_usd` never counts", RequiredBy: "yes",
			Description: "USD per million input tokens the provider reads fresh, a non-negative number, `0` where it charges nothing for them."},
		{Name: "output", Default: "none: a model priced without it is refused, since a price left out would be a cost `bounds.daily_usd` never counts", RequiredBy: "yes",
			Description: "USD per million output tokens, a non-negative number."},
		{Name: "cache_write", Default: "none: a model priced without it is refused, since a price left out would be a cost `bounds.daily_usd` never counts", RequiredBy: "yes",
			Description: "USD per million input tokens written to the provider's cache, a non-negative number, `0` where it charges nothing for them."},
		{Name: "cache_read", Default: "none: a model priced without it is refused, since a price left out would be a cost `bounds.daily_usd` never counts", RequiredBy: "yes",
			Description: "USD per million input tokens read from the provider's cache, a non-negative number."},
	}},
	{Path: conversationStoreKey, Members: []member{
		{Name: "dsn_file", Default: "none: under `runtime.kubernetes.session_store: postgres` the answer loop is then off, as with no `answers`, and the loader warns", RequiredBy: "when `runtime.kubernetes.session_store` is `postgres` and the answer loop is to run",
			Description: "A file holding the `postgres://` URL of the session database, through which the daemon is to read and append to the conversations, kept as a path: a relative path resolved against this file's directory, and against the working directory too where this file was named by a relative path, and an absolute one kept as written; the loader does not read the file, and no daemon code reads it yet. `cloudsql-iam` refuses the key rather than leaving it inert."},
		{Name: "user", Default: "none: under `runtime.kubernetes.session_store: cloudsql-iam` the answer loop is then off, as with no `answers`, and the loader warns", RequiredBy: "when `runtime.kubernetes.session_store` is `cloudsql-iam` and the answer loop is to run",
			Description: "The IAM login the daemon signs in as to `runtime.kubernetes.session_database`'s instance and database, through a Cloud SQL proxy of its own over the daemon's own cloud identity; `postgres` refuses the key rather than leaving it inert."},
	}},
	{Path: answersKey + ".bounds", Members: []member{
		{Name: "answer_seconds", Default: "`180`", RequiredBy: "no",
			Description: "How many seconds one answer may take, its model calls and tool calls together."},
		{Name: "model_calls", Default: "`8`", RequiredBy: "no",
			Description: "How many model calls one answer may make; the last one allowed offers no tool, so it must be the reply."},
		{Name: "output_tokens", Default: "`4000`", RequiredBy: "no",
			Description: "How many output tokens one model call may write."},
		{Name: "gh_seconds", Default: "`30`", RequiredBy: "no",
			Description: "How many seconds one `gh` or `dispatch` call may run."},
		{Name: "gh_output_chars", Default: "`60000`", RequiredBy: "no",
			Description: "How many characters of a `gh` or `dispatch` call's output, or of a `web_search` call's result, the model reads; the rest is cut with a note saying how much. It also bounds the daemon's own `gh` reads for an answer, the lookup of a call's comment or review after a restart among them, at `gh_output_chars` times `gh_calls` characters, and a read past that bound is refused rather than cut."},
		{Name: "gh_calls", Default: "`20`", RequiredBy: "no",
			Description: "How many `gh` and `dispatch` calls one answer may make, counted per tool: at most this many `gh` calls, and apart from them at most this many `dispatch` calls, an earlier run's calls of the same question counted. A `web_search` call has a bound of its own, 3 an answer."},
		{Name: "concurrent", Default: "`4`", RequiredBy: "no",
			Description: "How many conversations the project answers at once; the questions to one conversation always run one after another."},
		{Name: "daily_usd", Default: "`50`", RequiredBy: "no",
			Description: "How many USD the project spends on answers a UTC day, a positive number; an answer past it is not made (`over_limit`). The limit is checked before each answer starts, and the answers already running when the day reaches it can take the day past it, by at most `concurrent` answers' cost."},
	}},
	{Path: kubernetesKey + ".sandbox", Members: []member{
		{Name: "type", Default: "`gvisor`", RequiredBy: "no",
			Description: "The sandbox of every issue pod of the project and of its controller's pod: `gvisor` or `microvm`; a change moves the controller's pod at its next launch that installs nothing. After `legion claims stop` of its claim, the controller keeper's retry builds the new pod."},
		{Name: "canary_issues", Default: "`[]`", RequiredBy: "no",
			Description: "The issue keys, each exact and named once, whose pods run in the sandbox `type` does not name: in a microVM on a gVisor project, in gVisor on a microVM project; the list never moves the controller's pod."},
		{Name: "microvm", Default: "none: a block that an issue pod in a microVM needs and the file leaves out is refused", RequiredBy: "when `type` is `microvm` or `canary_issues` names an issue",
			Description: "Where a microVM pod runs: its ComputeClass, its RuntimeClass and guest memory, a microVM issue pod's workspace volume's StorageClass and the pod-local metadata endpoint; a block while no issue pod runs in a microVM is read and does nothing."},
		{Name: "virtual", Default: "no issue pod mounts a virtual workspace", RequiredBy: "no",
			Description: "The issues and repositories whose microVM issue pods mount a virtual workspace at `/vws/workspaces/<owner>/<repo>/<issue>`, served by a privileged `vws` sidecar on a pod-owned raw block device instead of a checkout. An issue named here whose pod runs in gVisor is refused. A change applies to the next pod, but an existing kept checkout volume stays in use while `microvm.keep_volume` is true."},
	}},
	{Path: kubernetesKey + ".sandbox.microvm", Members: []member{
		{Name: "compute_class", Default: "none: refused while an issue pod runs in a microVM", RequiredBy: "when `type` is `microvm` or `canary_issues` names an issue",
			Description: "The GKE ComputeClass whose nodes run the microVM pods, which a microVM pod selects by `cloud.google.com/compute-class` in place of any class `scheduling.node_selector` names, and whose taint it tolerates."},
		{Name: "runtime_class", Default: "`" + defaultMicroVMRuntimeClass + "`", RequiredBy: "no",
			Description: "The RuntimeClass every microVM pod runs under, an issue's and the controller's, named as a Kubernetes DNS-1123 subdomain (lowercase letters, digits, `-` and `.`, starting and ending with a letter or digit, in at most 253 characters), such as one whose fixed overhead leaves room for `default_memory`; a change reaches an issue's microVM pod when that pod is next made, and the controller's at its next launch that installs nothing, and a gVisor pod runs under `gvisor` whatever this says."},
		{Name: "default_memory", Default: "`" + strconv.Itoa(defaultMicroVMMemory) + "`", RequiredBy: "no",
			Description: "The memory, in MiB and above 0, each microVM pod's guest boots with before its container's limit is added, which the pod asks of Kata by the annotation `io.katacontainers.config.hypervisor.default_memory`; past the RuntimeClass's fixed overhead it lets the guest outgrow the room the node keeps for it, a change replaces each running microVM pod as `runtime_class` does, and a gVisor pod carries no such annotation."},
		{Name: "storage_class", Default: "`runtime.kubernetes.storage_class`", RequiredBy: "no",
			Description: "The StorageClass a microVM issue pod's own workspace volume is provisioned from; the controller's disk stays on `runtime.kubernetes.storage_class` in either sandbox."},
		{Name: "keep_volume", Default: "`false`", RequiredBy: "no",
			Description: "Whether a non-virtual microVM issue pod's workspace volume outlives the pod. The issue's Sandbox owns the claim through pod ends and the release of a pod no claim of the issue uses; deleting the Sandbox deletes the claim. Virtual and gVisor issue pods do not keep a volume under this setting."},
		{Name: "keep_volume_limit", Default: "no limit", RequiredBy: "no",
			Description: "The most issue Sandboxes of the project that own a kept claim, a non-negative integer that needs `keep_volume: true`. The daemon counts the project's Sandboxes that own a kept claim, scoped ones included, before it creates an issue Sandbox with one; at the limit it creates the Sandbox with the pod-owned disk `keep_volume: false` gives, records the refusal on the Sandbox, writes a `KeptVolumeLimitReached` Event on it, and tells the issue's roles its disk is not kept. A launch whose Codex workspace needs a kept volume makes no Sandbox at the limit and waits for room. In the first minute after the daemon starts, a launch that would get a kept claim below the limit waits for that minute to end, because a create an earlier daemon sent can still land. A Sandbox that owns a kept claim keeps it when the limit is lowered. A limited Sandbox keeps its pod-owned disk until the Sandbox is deleted; the issue's next new Sandbox is counted again."},
		{Name: "block_work", Default: "omitted", RequiredBy: "no",
			Description: "Use an ext4 workspace and seed the worker image's Lean toolchain on a pod-owned block disk. The change takes effect the next time a selected microVM issue pod starts. It requires `keep_volume: false` and reserves the `work-mount` and `workdisk-state` volumes, the `/work` mount, and the worker image's `/usr/local/libexec/legion-workdisk-launcher` and `/usr/local/libexec/legion-seed-lean`."},
		{Name: "metadata", Default: "a microVM pod's launcher serves no metadata endpoint", RequiredBy: "no",
			Description: "Has each microVM pod's launcher serve the metadata server's paths for the pod's own account at `127.0.0.1:8169`, exchanging the pod's projected token at Google's Security Token Service, for a microVM pod that does not reach the node's metadata server."},
	}},
	{Path: kubernetesKey + ".sandbox.microvm.block_work", Members: []member{
		{Name: "image", Default: "none", RequiredBy: "yes",
			Description: "The approved workdisk helper image, pinned by SHA-256 digest. A selected pod runs it first as the `workdisk-mount` init container, which holds the disk, formats or reuses it, mounts ext4 at `/work` and exits, and then as the `workdisk` sidecar, which holds no disk and reports how full `/work` is. The image must provide `workdisk issue` and `workdisk fill`."},
		{Name: "worker_image", Default: "`runtime.kubernetes.image`", RequiredBy: "no",
			Description: "The worker image for selected new pods, pinned by SHA-256 digest. Each boot probes it as it probes `runtime.kubernetes.image`, through `/usr/local/libexec/legion-workdisk-launcher`, and refuses an image that lacks the launcher or `/usr/local/libexec/legion-seed-lean` or does not confirm the daemon's API contract. Other pods use the project's worker image."},
		{Name: "issues", Default: "all microVM issues", RequiredBy: "no",
			Description: "When present, restrict block work to these exact issue keys. A selected issue cannot use a virtual workspace or run in gVisor, so the list is required when `virtual` names any issue or repository."},
	}},
	{Path: kubernetesKey + ".sandbox.microvm.metadata", Members: []member{
		{Name: "workload_pool", Default: "none: a block that names no pool is refused", RequiredBy: "yes",
			Description: "The cluster's Workload Identity pool, `<PROJECT_ID>.svc.id.goog`: the projected token's audience, and the account and project the endpoint answers."},
		{Name: "identity_provider", Default: "none: a block that names no provider is refused", RequiredBy: "yes",
			Description: "The cluster's identity provider, `https://container.googleapis.com/v1/projects/<PROJECT_ID>/locations/<LOCATION>/clusters/<CLUSTER>`, which with the pool makes the token exchange's audience."},
		{Name: "service_account", Default: "the endpoint serves the federated token", RequiredBy: "no",
			Description: "Google service account email. The launcher uses the exchanged token to mint an access token for this account. Its policy must authorize the pod's workload identity."},
	}},
	{Path: kubernetesKey + ".sandbox.virtual", Members: []member{
		{Name: "issues", Default: "`[]`", RequiredBy: "no",
			Description: "The issue keys, each exact and named once, whose pods mount a virtual workspace; each must run in a microVM, by `type: microvm` or, on a gVisor project, by `canary_issues`."},
		{Name: "repositories", Default: "`[]`", RequiredBy: "no",
			Description: "The repositories, each `owner/name` and named once in any case, every issue of which mounts a virtual workspace; refused unless `type` is `microvm`, and an issue `canary_issues` moves into gVisor keeps its checkout."},
		{Name: "disk_size", Default: "`" + defaultVirtualDiskSize + "`", RequiredBy: "no",
			Description: "The size of the raw block device each virtual workspace's pod claims, on the `microvm` block's StorageClass, which holds the workspace's record of changes and its object cache."},
		{Name: "listing", Default: "`" + string(VirtualListingWhole) + "`", RequiredBy: "no",
			Description: "How the workspace lists a commit's tree: `whole` lists every path when it mounts, `lazy` each directory when it is first looked up."},
		{Name: "git_cache", Default: "none", RequiredBy: "when `issues` or `repositories` names a virtual workspace",
			Description: "The operator's HTTPS Git cache base URL, which serves each repository at `/<owner>/<name>`. The vws sidecar and workspace-init send the pod's GitHub lease to the cache and trust the certificate authority in ConfigMap `git-cache-client`."},
		{Name: "warm_pool", Default: "`{}`: no warm pod", RequiredBy: "no",
			Description: "How many pods of each repository, `owner/name: N` for a repository `repositories` names, the daemon keeps started with no issue, in a virtual workspace's shape: a new issue of that repository whose pod mounts a virtual workspace takes one in place of a new pod, its launcher given the issue's secrets over the daemon's connection and its workspace provisioned then; the daemon starts another in its place."},
	}},
}

var nestedByPath = func() map[string]*memberGroup {
	byPath := make(map[string]*memberGroup, len(nestedKeys))
	for i := range nestedKeys {
		byPath[nestedKeys[i].Path] = &nestedKeys[i]
	}
	return byPath
}()

type ConfigKey struct {
	Name        string            `json:"name"`
	Default     string            `json:"default"`
	Required    string            `json:"required"`
	Description string            `json:"description"`
	Nested      []ConfigNestedKey `json:"nested"`
}

type ConfigNestedKey struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Default     string `json:"default"`
	Required    string `json:"required"`
	Description string `json:"description"`
}

func ConfigReference() []ConfigKey {
	entries := make([]ConfigKey, len(topLevelKeys))
	for index, row := range topLevelKeys {
		entry := ConfigKey{
			Name:        row.Name,
			Default:     row.Default,
			Required:    row.RequiredBy,
			Description: row.Description,
			Nested:      []ConfigNestedKey{},
		}
		for _, group := range nestedKeys {
			if group.topLevel() != row.Name {
				continue
			}
			for _, key := range group.Members {
				entry.Nested = append(entry.Nested, ConfigNestedKey{
					Path:        group.Path,
					Name:        key.Name,
					Default:     key.Default,
					Required:    key.RequiredBy,
					Description: key.Description,
				})
			}
		}
		entries[index] = entry
	}
	return entries
}
