package config

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
			Description: "The daemon's own record database, as a `postgres://…` connection string; the agents' conversations live in another database: `runtime.tmux.session_dsn_file` names it under tmux, and `runtime.actors.session_dsn_file` and `daemon_session_dsn_file` under actors. A `default_query_exec_mode` of `exec` or `simple_protocol` is refused: in those modes pgx learns no parameter's type from the server, and the store needs that type to apply the text rule or the JSON rule to each value it writes. A URL holding an unencoded `@` after its user name and password (in the host, the database name or the query, a query value included) is refused by the key alone: that is where a password holding an `@` or a `/` leaves part of itself, which pgx reads as the host, the port, the database or a query and every connection error prints. Write each such `@` in a password, a user name or a query value as `%40` (pgx decodes it there, so `?user=sa%40project.iam` serves a Cloud SQL IAM user) and a `/` in a password as `%2F`; a database name holding an `@` is refused however it is written. So is a URL whose first `@` follows a password in its query: write a `?` in a user name or password as `%3F`. So is a value that names the postgres scheme but is no lower-case `postgres://` or `postgresql://` URL with nothing before it; any other value with a key holding a character no keyword has (only ASCII letters, digits, `_`, `.` and, after the first, `$`: a misspelt scheme such as `postgress://` or `postgresql+psycopg2://`); and a DSN, keyword or URL, with a value other than a password that pgx or the server prints (its user, database, host or hostaddr, a URL's decoded from its user info, path or query) holding `://` anywhere, a user holding a `:`, a database holding an `@`, or a host or hostaddr holding an `@`, an `=`, or a `:` in an entry that is no IP address or socket directory: pgx sends such a key to the server, or names such a value in its error, password and all. A key of a URL's query no keyword's shape has is refused too, and so is a value of any key but a password holding `://` and then an `@` anywhere after it, a URL with a user name or a password: a password can hold a `/`, `?`, `#` or space, so a URL value with an `@` in its path is refused as well. A Cloud SQL socket such as `host=/cloudsql/acme-postgres:us-central1:db`, an IPv6 host, and a password or an `sslpassword` such as `Postgres:Admin1` are kept. A keyword DSN pgx cannot parse is named by the key alone, with none of pgx's text.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.PostgresDSN = v }),
		},
		{
			Name: "port", Default: "`13370`", RequiredBy: "no",
			Description: "The TCP port the daemon's API listens on, which every pane reaches it at.",
			Read:        reads(readInt, func(f *fileConfig, v *int) { f.Port = v }),
		},
		{
			Name: "bind", Default: "`127.0.0.1`", RequiredBy: "no",
			Description: "The address the daemon's API listens on.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.Bind = v }),
		},
		{
			Name: "daemon_url", Default: "`http://127.0.0.1:<port>`", RequiredBy: "no",
			Description: "The daemon's API as the panes it starts are told to reach it, with no trailing slash.",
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
			Description: "The TCP port the worker stream listens on, which every role's launcher dials; it must differ from `port`.",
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
			Description: "Who runs the project's controller: `operator`, a person with `legion controller start`, or `daemon`, an actor the daemon launches and keeps running (a pane of its own window under `runtime: tmux`), which needs `dispatch_url`.",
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
			Description: "How a pane starts Oh My Pi on the daemon's own host, as `mise x <tool> -- omp`, which runs the tool's own `bin/omp` (`mise where <tool>`) with the pane's launcher directory put back first on `PATH`, ahead of any directory mise puts there; the actor runtime does not read it, since every actor runs the worker image's Oh My Pi.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.OmpInvocation = v }),
		},
		{
			Name: "omp_launch_prefix", Default: "a pane runs Oh My Pi with no prefix", RequiredBy: "no",
			Description: "An argv every pane's Oh My Pi launch is wrapped in; the actor runtime does not read it, since every actor runs the worker image's Oh My Pi, and it may not run `secrets`, which `provider_keys` is for.",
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
			Name: "dispatch_url", Default: "the daemon runs no workflow", RequiredBy: "when runtime is actors: the workflow is what launches every actor",
			Description: "Dispatch's service base URL. Clients append `/mcp` where needed. Setting it configures the workflow, which requires `nats_urls`, a `projects` entry for the daemon's own project and `dispatch_token_broker: true`. Under `runtime: tmux`, the shared file requirement follows `dispatch_token_file`.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.DispatchURL = v }),
		},
		{
			Name: "dispatch_token_file", Default: "none", RequiredBy: "when `dispatch_url` is configured, except under brokered tmux where `worker_backends` names Codex and no Claude Code",
			Description: "The file holding the shared bearer Legion's legacy agents present to Dispatch. The daemon copies it for the panes that need it. Under brokered tmux, the Codex and Oh My Pi backends trade for their own Dispatch credentials. A Codex deployment with only those two backends leaves this file unread and makes no pane copy. With `dispatch_url` set, every other tmux deployment requires the file, also one with Oh My Pi alone.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.DispatchTokenFile = v }),
		},
		{
			Name: "dispatch_token_broker", Default: "`false`: the daemon's boot refuses a configured `dispatch_url`, since Dispatch takes a step's handoff record only from the issue project's own proven daemon", RequiredBy: "when `dispatch_url` is configured",
			Description: "Whether the daemon trades its machine identity at the secrets broker (`AGENT_SECRETS_URL` and `AGENT_SECRETS_MACHINE_IDENTITY`) for a token of the session `legion-daemon:<project>`. The setting requires `dispatch_url`. Under tmux each Oh My Pi and Codex pane trades its own Dispatch session. Under tmux `dispatch_token_file` is required too, unless `worker_backends` names Codex and no Claude Code.",
			Read:        reads(readBool, func(f *fileConfig, v *bool) { f.DispatchTokenBroker = v }),
		},
		{
			Name: "envoy_url", Default: "`http://127.0.0.1:9020`", RequiredBy: "when runtime is actors: an actor cannot reach the loopback listener it defaults to",
			Description: "The Envoy listener the daemon and every agent reach each other through.",
			Read:        reads(readString, func(f *fileConfig, v *string) { f.EnvoyURL = v }),
		},
		{
			Name: "envoy_token_file", Default: "none: the roles receive no Envoy bearer, and the daemon presents the listener its own broker token under `runtime: actors` and no credential elsewhere", RequiredBy: "no",
			Description: "The file holding the Envoy listener's API token; the daemon presents it to the listener and hands each launch its own copy. Under `runtime: actors` it may be left out: each actor's sessions then trade their own broker tokens, and the daemon trades its own pod identity at the secrets broker (`AGENT_SECRETS_MACHINE_IDENTITY`, `AGENT_SECRETS_MACHINE_TOKEN_FILE`, `AGENT_SECRETS_URL`) for a token of its session `legion-daemon:<project>`, which it presents as `Authorization: DPoP` beside a proof of each request's URL, so `envoy_url` must be the listener's own `ENVOY_PUBLIC_URL`.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.EnvoyTokenFile = v }),
		},
		{
			Name: "nats_urls", Default: "none: the daemon reads no notification stream", RequiredBy: "when `dispatch_url` is configured: the workflow's intake reads Envoy's notification stream",
			Description: "The NATS URLs the daemon and every role's Envoy client connect to, in order and each once; the daemon reads Dispatch's issue events and each repository's GitHub events from the notification stream they carry.",
			Read:        reads(readNatsURLs, func(f *fileConfig, v []string) { f.NatsURLs = v }),
		},
		{
			Name: "native_nats_urls", Default: "none: an agent has servers for the native path only where its own `envoy.json` names them", RequiredBy: "no",
			Description: "The NATS URLs every agent's Envoy client connects to when the Envoy listener puts its session on the native path, in order and each once; each agent receives them as `ENVOY_NATIVE_NATS_URL`, and the daemon itself connects to none of them. Where one set of servers carries both paths, name it here and in `nats_urls`.",
			Read:        reads(readNatsURLs, func(f *fileConfig, v []string) { f.NativeNatsURLs = v }),
		},
		{
			Name: "nats_nkey_seed_file", Default: "the agents connect to NATS with no nkey user", RequiredBy: "no",
			Description: "The file holding the agents' NATS nkey user seed, readable by its owner alone; the daemon hands it to each launch as `NATS_NKEY_SEED`.",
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
			Name: "projects", Default: "none: a file that configures the workflow is refused without it", RequiredBy: "when any of `dispatch_url`, `dispatch_token_file` and `github_apps` is set or `dispatch_token_broker` is true",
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
			Description: "The repositories that moved, each pair naming the repository as the records hold it and the repository GitHub holds it under now, which the daemon then treats as one repository wherever it compares a name; the equivalence is read-side only, and this release also writes each pair's new name over its old one on the stored records once, at boot and at the end of each issue's run, logging the rows each table still holds on the old name, so a pair stays here until that count is zero (dispatch://INFRA-3532's own change removes the pass).",
			Read:        reads(readRepositoryRenames, func(f *fileConfig, v []ghrepo.Rename) { f.RepositoryRenames = v }),
		},
		{
			Name: leakCheckKey, Default: "`LEGION_LEAK_CHECK_REPOSITORY` and `LEGION_LEAK_CHECK_MANIFEST_SHA256` in the daemon's environment; with neither, the deployment runs no shared leak check", RequiredBy: "no",
			Description: "The deployment's shared public leak check: the repository it is published from by tag, which the daemon reads at the worker image's pin and pushes to every role, and the check's manifest digest, one sha256 over every file it runs from; with no check named, roles start without one and no write is refused for its absence.",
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
			Name: "github_apps", Default: "none: a file that configures the workflow is refused without it", RequiredBy: "when any of `dispatch_url`, `dispatch_token_file` and `projects` is set or `dispatch_token_broker` is true",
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
			Description: "A PEM bundle of the certificate authorities git trusts for `git_base_url` and for no other host, which the daemon reads at boot and hands to every launch and workspace provision; it is refused without `git_base_url`. The bundle reaches each git as `http.<git_base_url>/.sslCAInfo`, a defence of the deployment's processes and not a boundary against a role, which runs as the same user and sets the environment of the git it starts.",
			Read:        reads(readNonEmptyString, func(f *fileConfig, v *string) { f.GitCAFile = v }),
		},
		{
			Name: "runtime", Default: "`tmux`, with no block", RequiredBy: "no",
			Description: "Where the agents run: the scalar `tmux`, the daemon and every pane on one host, or a one-key mapping, `{tmux: {…}}` or `{actors: {…}}`, whose block the loader reads; a bare `actors` scalar is refused, since the block is the only source of what an actor needs. Under `actors` the daemon runs each issue's roles, and the project's controller, in Agent Substrate actors, and needs `tls_cert_file` and `tls_key_file`: each actor's launcher dials the worker stream over WSS, which the daemon serves only on its TLS API listener.",
			Read: func(value *yaml.Node, key string, file *fileConfig) error {
				tmux, actors, err := readRuntime(value)
				if err != nil {
					return err
				}
				file.Tmux, file.Actors = tmux, actors
				return nil
			},
		},
		{
			Name: callerRecordsKey, Default: "the daemon reads and writes no caller record, so an agent's model call takes its class from the gateway's other sources; the gateway stops counting a record 3 minutes after its `writtenAt`, so removing the block needs no other step", RequiredBy: "no",
			Description: "Where the daemon writes its project's caller record, which the model gateway reads for a call's class: the ConfigMap `<project>-callers` in the namespace `model-gateway-callers`, which the deployment makes. The daemon's identity needs get and update on `configmaps` with `resourceNames` `<project>-callers` in that namespace, and no other verb. The runtime tells the daemon its callers; a runtime that tells it none refuses the block at boot.",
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
			Description: "The phase workers that use another backend. Every role defaults to Oh My Pi (`omp`). Claude Code (`claude`) runs phase workers, and the architect and the controller where `acp_roles` names them. Codex (`codex`) runs only the implementer. Configure its Responses gateway with `LEGION_CODEX_BASE_URL` and `LEGION_CODEX_MODEL`. `LEGION_CODEX_TAGS_COMMAND`, when set, is a shell command each Codex launch runs once in its own environment; Codex sends what it prints as the gateway's `x-litellm-tags` request header, and a command that fails or prints a control character stops the launch. Under tmux, `LEGION_CODEX_TOKEN_FILE` names an absolute gateway bearer-token file. A controller that a person starts runs on Oh My Pi. A role that a plan or a repository defines runs the program of the built-in role of its type where `acp_roles` names that role, and Oh My Pi otherwise.",
			Read:        reads(readWorkerBackends, func(f *fileConfig, v map[claim.Role]runtime.Backend) { f.WorkerBackends = v }),
		},
		{
			Name: codexIssuesKey, Default: "`[]`", RequiredBy: "no",
			Description: "The operator's list of exact issue keys in `project`, each named once, for example `[DEMO-123]`. A listed issue admitted for scoped Codex runs its built-in implementer on Codex. Leave `worker_backends.implementer` unset or set it to `omp`. The Codex thread lives on the issue's volume, so the key needs a runtime that keeps that volume for the issue's life: actors, where each issue's actor keeps its volume until the issue's cleanup, so a selected issue needs nothing more of its own; the tmux runtime refuses it. `runtime.actors.env` must name the gateway by an https `LEGION_CODEX_BASE_URL`, because each actor's model token goes to it. Configure its Responses gateway with `LEGION_CODEX_BASE_URL` and `LEGION_CODEX_MODEL`, and its request tags with `LEGION_CODEX_TAGS_COMMAND` as `worker_backends` says.",
			Read:        readCodexIssues,
		},
		{
			Name: acpRolesKey, Default: "`[]`: every role gets its task over the daemon's own connection", RequiredBy: "no",
			Description: "The roles whose agent the launcher runs as a program of its own, and which read their task from Dispatch instead of taking it from the daemon. `architect`, `planner`, `implementer`, `tester`, `reviewer`, `merger` and `controller` are taken. `worker_backends` must give each role listed `omp`, the default, or `claude`; Codex is refused. With `implementer` listed, `codex_issues` must be empty. `controller` needs `controller: daemon`; it has no task, and gets its first words as a message. Under `runtime.actors` the controller runs on Oh My Pi only. Each such agent presents the token of `dispatch_token_file` to Dispatch. Under tmux, for a role on Claude Code, the daemon's machine also needs `claude-agent-acp` and `activate-role`, on `PATH` or named by `LEGION_CLAUDE_AGENT_ACP_PATH` and `LEGION_ACTIVATE_ROLE_PATH`. A role that is not listed keeps the way in which the daemon sends it the text of its task.",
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
			Description: "How many minutes a project release waits for the roles of each issue before it cuts the turns that still run, unless `legion release --bound` names another bound; decimals allowed.",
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
			Description: "How many issues may hold an open pod-update round at once, a round being the ask, to each role of its issue that it waits for, to push its work, let its subagents and background jobs finish or stop them, push what they made and wait. Refused unless the runtime is `kubernetes`: no other runtime runs a pod for a round to replace.",
			Read:        reads(roundCap, func(f *fileConfig, v *int) { f.PodUpdateMaxOpenRounds = v }),
		},
		{
			Name: "pod_update_rounds_per_minute", Default: "no limit at all: a sweep opens as many rounds as it has issues for", RequiredBy: "no",
			Description: "How many pod-update rounds one sweep of the daemon opens; a sweep within 50 seconds of the last opening opens none. Refused unless the runtime is `kubernetes`: no other runtime runs a pod for a round to replace.",
			Read:        reads(roundCap, func(f *fileConfig, v *int) { f.PodUpdateRoundsPerMinute = v }),
		},
		{
			Name: "controller_wake_interval_seconds", RequiredBy: "no",
			Description: "How often the daemon wakes the project's controller.",
			Positive:    &positiveKey{Value: 3600, Duration: func(c *Config) *time.Duration { return &c.ControllerWakeInterval }},
		},
		{
			Name: "controller_session_max_age_hours", Default: "`72`", RequiredBy: "no",
			Description: "Under `controller: daemon`, how many hours old the project controller's session may grow, read from its ID or counted from its first registration where the ID tells no time, before a launch the daemon makes of it starts a fresh session instead of resuming it: every launch of the controller that no operator's request raised, a death's, a launch failure's, a stale-plugin refresh's, the keeper's retry or resume, and the boot relaunch of an unfinished launch among them. The daemon stops no live controller for its age. A task an operator delivers to a queued controller, whose session ended, or the operator's retry of a controller held for failed launches, keeps the session. The fresh session is told which session it replaces and why. Decimals allowed; `0` turns the rule off.",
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
			Description: "How long a launch waits for a role's launcher to connect.",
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
			Description: "How long a role's stop gives its agent to exit before the daemon kills it. Under actors the role's launcher ends its shim when this grace runs out, so the shim's own stop must fit inside it, and the loader refuses a shorter value than that stop needs.",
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
			Description: "How long the daemon's slow commands run, each operation of the pane-user probe (at most one minute) among them.",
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
			Description: "The repository the shared public leak check is published from, as `owner/name`: its `leak-check` directory at the tag the worker image pins (`LEGION_LEAK_CHECK_TAG`) is what the daemon reads, with a read-only token of its implement App, and pushes to every role."},
		{Name: "manifest_sha256", Default: "`LEGION_LEAK_CHECK_MANIFEST_SHA256` in the daemon's environment", RequiredBy: "when `repository` is set: the two are set together or not at all",
			Description: "The check's manifest digest at that tag, 64 lowercase hex digits: the SHA-256 of the `sha256sum` output for the tag's home files in `shared/leakcheck/install-files.txt` order. For `leak-check-v69` and later, run `(cd leak-check && sha256sum public-leak-check.sh public_leak_check.py README.md must-pass-lines.txt gitleaks.toml) | sha256sum`. For earlier tags, omit `gitleaks.toml`. Every role is told it, a role starts no agent unless its install's manifest digest is it, and a role refuses every write for want of a check or under a check whose manifest digest is anything else, so a launcher script edited beside an unchanged program is refused. It does not decide which `legion gh` calls the check alone reads: a call that writes nothing is read so only where the check's program hashes to the digest the release's read rule was proven against, which the release compiles in."},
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
			Description: "The App the implement role works as — the implementer, the merger and each role of an issue's plan of the type implementation — whose token clones every issue's workspace and pushes and lands the change; with two Apps, no review of Legion's reviewer comes from it."},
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
			Description: "Oh My Pi settings for every role of a memory-group tree, as absolute paths. They follow the operator and role overlays in `PI_CONFIG_FILES`."},
		{Name: "instructions", Default: "a memory-group role's system prompt gains nothing", RequiredBy: "no",
			Description: "One Markdown file on the daemon's own disk, whose text the daemon reads at boot, and again before each launch, and appends to every memory-group role's system prompt, after the deployment's own instructions."},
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
		{Name: "session_store", Default: "`files`", RequiredBy: "no",
			Description: "Where every pane's Oh My Pi is to keep its sessions: `files`, on the daemon's own host, or `postgres`, as rows of the database `session_dsn_file` names; any other value is refused. This release's loader reads and checks the key, and no daemon code reads it yet, so every pane keeps its sessions as files whatever it says."},
		{Name: "session_dsn_file", Default: "none: `postgres` is refused without it", RequiredBy: "when `session_store` is `postgres`",
			Description: "The file holding the `postgres://` URL of that database, kept as a path: a relative path resolved against this file's directory, and against the working directory too where this file was named by a relative path, and an absolute one kept as written; the loader does not read the file, and no daemon code reads it yet. Panes are to read it, so give its login no rights beyond that database; `files` refuses the key rather than leaving it inert."},
	}},
	{Path: callerRecordsKey, Members: []member{
		{Name: "issuer", Default: "none: a block that names no issuer is refused", RequiredBy: "yes",
			Description: "The exact `iss` of the tokens the project's agents present to the model gateway, an https URL that the deployment sets; the daemon does not derive it. An entry whose issuer differs from the token's `iss` counts for nothing."},
		{Name: "kubeconfig", Default: "the daemon's own in-cluster credentials, since the daemon runs in the cluster where the gateway reads the record", RequiredBy: "no",
			Description: "The kubeconfig that reaches the record's cluster, as a path resolved against this file's directory; the daemon refuses an `exec` user, because client-go does not end its credential command when a request ends, and an `auth-provider` user, because client-go does not make an `auth-provider` plugin end its work when a request ends."},
		{Name: "context", Default: "the kubeconfig's own current context", RequiredBy: "when the kubeconfig sets no current context",
			Description: "Which context of that kubeconfig reaches the record; naming one requires `kubeconfig`."},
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
			Description: "Plain variables every role of an actor is told: the model route's `PI_CONFIG_FILES` and endpoint settings among them. A credential-shaped name is refused: an actor's roles sign in with its actor token."},
		{Name: "model_routes_file", Default: "none: a block that names no file is refused", RequiredBy: "yes",
			Description: "The clean absolute path, in the daemon's own pod, of the operator's Oh My Pi model-routes file (`models.yml`): a top-level `providers` mapping, each provider a mapping that names its `baseUrl`. The daemon reads it at boot and refuses to start while it is missing, is not such a file, names a provider with no `baseUrl`, or names a `baseUrl` (of a provider, a model or a model override) whose host and port are not `egress.model_gateway`, the one model host an actor's egress passes. Each Oh My Pi start in an actor writes its own copy, every other key kept, at `/home/legion/.omp/profiles/legion/agent/models.yml` in the role's own home before Oh My Pi starts: each provider's and model's `apiKey` is the command that GETs `token_routes.model_gateway`'s actor token, and a header whose value was the provider's `apiKey` is that command too. A change reaches the starts after the daemon's next boot. Every actors project names it: only Oh My Pi may run the architect, so every project runs Oh My Pi."},
		{Name: "plugins", Default: "a relaunch installs the pair the release workflow linked into this binary", RequiredBy: "no",
			Description: "The exact pi-legion and pi-envoy pair a stale-plugin relaunch installs into an actor's role, in place of the template image's own copies."},
		{Name: "actor_token_issuers", Default: "none: a block that names no issuer is refused", RequiredBy: "yes",
			Description: "The actor-token issuers the daemon trusts, one for each Agent Substrate stack, each with its `url` and an optional `ca_file`, each named once: the daemon reads each issuer's keys by OIDC discovery and refuses a token that another issuer signed."},
		{Name: "token_routes", Default: "none: a block that names no routes is refused", RequiredBy: "yes",
			Description: "The HTTPS origins of the actor-token routes the egress gateway inspects, one for each audience and each origin its own: `launcher`, `model_gateway` and `cipher`. A process in an actor GETs `<origin>/v1/actor-token` with no credential, and the gateway puts the actor token for that route's audience into the request."},
		{Name: "egress", Default: "none: a block that names no hosts is refused", RequiredBy: "yes",
			Description: "The hosts an actor reaches, each `host` or `host:port` with a lowercase DNS name and port 443 where none is named, from which the daemon writes each actor's egress policy: no host is both passed through and inspected."},
		{Name: "operators", Default: "the daemon serves no operator route", RequiredBy: "no",
			Description: "The operator route beside the worker stream: `POST /v1/requests` with the actor owner's requests (suspend, resume, reach-resume, rescue, move and return) for the daemon's own actors, each admitted by a TokenReview and two SubjectAccessReviews, in `agent-session-control`, that name the actor's atespace; and a rescue's claim writer and copy pod."},
		{Name: "move_from", Default: "the daemon moves no Sandbox and refuses to boot over an unfinished move", RequiredBy: "no",
			Description: "The old cluster of the project's Agent Sandbox runtime, while the project moves onto actors: the daemon lists the project's old Sandboxes there, fences each, pushes or rescues each issue's work and copies the controller's `/legion` into the controller's actor, and deletes each old Sandbox and its disk only after that is confirmed. An issue's first start on actors waits for its old Sandbox's work to be saved. Remove the block once `legion project move` reports no Sandbox and no unfinished move."},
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
	{Path: actorsMoveKey, Members: []member{
		{Name: "kubeconfig", Default: "the daemon's own in-cluster credentials", RequiredBy: "no",
			Description: "A clean absolute path to the kubeconfig of the cluster where the project's Agent Sandboxes ran."},
		{Name: "context", Default: "the kubeconfig's own current context", RequiredBy: "no",
			Description: "Which context of that kubeconfig the daemon uses; naming one requires `kubeconfig`."},
		{Name: "namespace", Default: "none: a block that names no namespace is refused", RequiredBy: "yes",
			Description: "The namespace of the project's Sandboxes and their disks: `runtime.kubernetes.namespace` of the daemon that ran them."},
		{Name: "copy_image", Default: "none: a block that names no image is refused", RequiredBy: "yes",
			Description: "The image of the copy pod, pinned by digest (`@sha256:…`), with `sh` and `tar`: it mounts an old disk read-only and runs `tar` over it, and nothing else reads the disk."},
		{Name: "copy_placement", Default: "the cluster's scheduler places the copy pod", RequiredBy: "no",
			Description: "Where the copy pod runs, with its `node_selector` and `tolerations`: on nodes that can attach the old disks, such as the nodes of a Hyperdisk's machine series."},
		{Name: "work_dir", Default: "the daemon's temporary directory", RequiredBy: "no",
			Description: "A clean absolute path in the daemon's pod where the daemon unpacks one disk's copy at a time while it rescues an issue's work or reads the controller's saved reports; it needs room for the largest disk's repositories and working copies."},
	}},
	{Path: actorsMovePlacementKey, Members: []member{
		{Name: "node_selector", Default: "none: a placement that names no node selector is refused", RequiredBy: "yes",
			Description: "The node labels of the nodes that can attach the old disks, at least one."},
		{Name: "tolerations", Default: "the copy pod tolerates no taint", RequiredBy: "no",
			Description: "The tolerations of those nodes' taints, each with its `key`, `operator` (`Equal`), `value` and `effect`."},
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
	{Path: actorsPluginsKey, Members: []member{
		{Name: "pi_legion", Default: "the pair the release workflow linked into this binary, which `legion version`'s second line names", RequiredBy: "when `pi_envoy` is set: a relaunch installs the pair together or not at all",
			Description: "The exact `@sjawhar/pi-legion` a stale-plugin relaunch installs into an actor's role, as an exact version, an absolute tarball path or an http(s) URL the actor can read through its egress, never a dist-tag or a range."},
		{Name: "pi_envoy", Default: "the pair the release workflow linked into this binary, which `legion version`'s second line names", RequiredBy: "when `pi_legion` is set: a relaunch installs the pair together or not at all",
			Description: "The exact `@sjawhar/pi-envoy` that relaunch installs beside it, in the same three forms."},
	}},
	{Path: answersKey, Members: []member{
		{Name: "routes_file", Default: "none: a block that names a provider and no routes file is refused", RequiredBy: "when `providers` names a provider",
			Description: "The Oh My Pi model-routes file (`models.yml`) the deployment's agents read, a relative path resolved against this file's directory and an absolute one kept as written. The loader reads it, `legion config check` included, for the names of its providers, the keys of its top-level `providers` mapping, and refuses a file it cannot read or parse or that holds no such mapping; no other daemon code reads it yet."},
		{Name: "providers", Default: "none: the answer loop is then off, as with no `answers`, and the loader warns", RequiredBy: "when the answer loop is to run: it names each model provider the loop may call",
			Description: "The model providers the loop may call, each keyed by the name `routes_file` gives it, whatever API it uses (`anthropic-messages`, `openai-responses`, `openai-completions`), with the endpoint it is called at and its key; a provider of the routes file with no entry here is one the loop does not call, and a key the routes file does not name is refused."},
		{Name: "prices", Default: "none: a block that names a provider and prices no model is refused", RequiredBy: "when `providers` names a provider",
			Description: "The USD price per million tokens of each model the loop may answer on, by the id its conversation names (`<provider>/<model>`), at least one and each a model of a provider `providers` names; a conversation on a model with no price is not answered on (`no_price`)."},
		{Name: "conversation_store", Default: "none: the loop reads each conversation where the runtime keeps it", RequiredBy: "no",
			Description: "The daemon's own way into the database the conversations live in. `runtime: tmux` and `runtime: actors` refuse the block, since under both the daemon reads every conversation from the database the runtime names (`runtime.tmux.session_dsn_file`, `runtime.actors.daemon_session_dsn_file`)."},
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
		{Name: "dsn_file", Default: "none", RequiredBy: "no",
			Description: "A file holding the `postgres://` URL of the session database, through which the daemon is to read and append to the conversations, kept as a path: a relative path resolved against this file's directory, and against the working directory too where this file was named by a relative path, and an absolute one kept as written; the loader does not read the file."},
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
