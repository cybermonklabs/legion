package main

const environmentHelp = `Environment

  ENVOY_CONFIG_FILE                 Absolute path to envoy.json.
  OMP_PROFILE, PI_CODING_AGENT_DIR   Select the Oh My Pi profile's settings.
  CLAUDE_CODE_CHILD_SESSION         Enables Claude Code's child-session settings.
  CLAUDE_CONFIG_DIR                 Directory holding Claude Code settings.
  OPENCODE_CONFIG_DIR               Directory holding OpenCode settings.
  XDG_CONFIG_HOME, HOME              Default settings directory, in that order.
  ENVOY_URL                         Listener URL.
  ENVOY_NATS_URL                    Legacy setting used to enable Envoy; the command uses HTTP.
  ENVOY_TOKEN_FILE, ENVOY_TOKEN      Listener bearer, in that order, before envoy.json.
  ENVOY_MAX_TIME                    Listener request time bound.
  ENVOY_MACHINE_ID                   Default broadcast machine; otherwise the system hostname.
  ENVOY_AGENT_SOCKET                Unix socket for the calling session.
  ENVOY_AGENT_SOCKET_KIND           Set to go-harness for turn-bound writes.
  ENVOY_SESSION_ID                  Session override under a running agent harness.
  OMP_SESSION_ID, AGENT_SESSION_OMP_ID, CLAUDE_CODE_SESSION_ID, CODEX_THREAD_ID,
  DISPATCH_SESSION_ID               Candidate session IDs under the running harness.
  OMPCODE, CLAUDECODE               Agent markers under a matching harness.
  AGENT_SECRETS_SESSION             Trade name when a session cannot be detected.
  AGENT_SECRETS_URL                 Broker URL.
  AGENT_SECRETS_MACHINE_IDENTITY    Broker identity kind.
  AGENT_SECRETS_MACHINE_AUDIENCE    Broker identity audience.
  AGENT_SECRETS_MACHINE_TOKEN_FILE  File containing the machine identity token.
  AGENT_SECRETS_POOL_AUDIENCE       Workload pool audience.
  AGENT_SECRETS_POOL_ACCOUNT        Account for workload pool exchange.
  AGENT_SECRETS_DEVICE_LOGIN_FILE   Location of the broker device login.
  AGENT_SECRETS_SIGNIN_CLIENT_ID    Sign-in client identifier.
  AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE  File containing the sign-in client secret.
  SLACK_POST_SECRET_NAME            Broker secret name for Slack posting.
  NO_COLOR                          Disable color when set and nonempty.

The Go command trades credentials itself. ENVOY_CREDENTIAL_COMMAND selected the
credential command used by the shell script. HOSTNAME and TMPDIR were inputs to
that script's machine and temporary-file handling.`

const outputHelp = `Output

Results go to stdout. Notes and errors go to stderr.
Resource commands return a server object, list commands return items, composite
commands return an object described by the command, and checks report passed and
reasons on success. Verbose command help lists each command's output fields.

--json prints successful resource and list responses as bytes from the server.
A failure prints one JSON problem object to stderr and leaves stdout empty.

--fields takes a comma-separated list of declared field names or JSON Pointers.
On a list, field selection applies to each item. Text shows one field's value
alone, or name and value for several fields. Missing values are null in JSON.

session list --json prints one page as a bare array. With --all, it follows every
page of one snapshot and returns an object with items and total. An incomplete
snapshot exits 1.`
