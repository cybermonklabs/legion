package main

const environmentHelp = `Environment

Settings file and listener:
  ENVOY_CONFIG_FILE                 Path of envoy.json; checked first.
  PI_CODING_AGENT_DIR               Holds envoy.json when OMP_PROFILE is set and not default.
  OMP_PROFILE                       Oh My Pi profile; see PI_CODING_AGENT_DIR.
  CLAUDE_CONFIG_DIR                 Holds envoy.json when CLAUDE_CODE_CHILD_SESSION is 1.
  CLAUDE_CODE_CHILD_SESSION         1 selects CLAUDE_CONFIG_DIR.
  OPENCODE_CONFIG_DIR               Holds envoy.json.
  XDG_CONFIG_HOME                   Holds legion/envoy.json.
  HOME                              Holds .config/legion/envoy.json; checked last.
  ENVOY_URL                         Listener URL; turns Envoy on unless envoy.json sets enabled.
  ENVOY_NATS_URL                    A server here turns Envoy on unless envoy.json sets enabled.
  ENVOY_TOKEN_FILE                  File that holds the listener bearer; checked first.
  ENVOY_TOKEN                       Listener bearer; after ENVOY_TOKEN_FILE, before envoy.token.

Session:
  ENVOY_AGENT_SOCKET                Socket of the calling session; its answer names the session.
  ENVOY_AGENT_SOCKET_KIND           go-harness: writes are bound to the harness's turn.
  ENVOY_MACHINE_ID                  This machine for session list --local and session broadcast.
  HOSTNAME                          This machine when ENVOY_MACHINE_ID is unset; unset, the output of hostname.
  ENVOY_SESSION_ID                  Session under any harness, checked before its own variables.
  OMP_SESSION_ID                    Session under Oh My Pi.
  CLAUDE_CODE_SESSION_ID            Session under Claude Code.
  AGENT_SESSION_OMP_ID              Session under Codex.
  CODEX_THREAD_ID                   Session under Codex when AGENT_SESSION_OMP_ID names none.
  DISPATCH_SESSION_ID               Session under any harness when its own variables name none.
  OMPCODE                           Marks an agent session under Oh My Pi.
  CLAUDECODE                        Marks an agent session under Claude Code.

Broker credential, traded when no bearer is set:
  AGENT_SECRETS_URL                 Broker URL.
  AGENT_SECRETS_MACHINE_IDENTITY    kubernetes, metadata, pool or github-actions; unset, no trade.
  AGENT_SECRETS_MACHINE_TOKEN_FILE  File that holds the machine identity token.
  AGENT_SECRETS_MACHINE_AUDIENCE    Audience of the machine identity token.
  AGENT_SECRETS_POOL_AUDIENCE       Workload identity pool of the pool identity.
  AGENT_SECRETS_POOL_ACCOUNT        Service account of the pool identity.
  ACTIONS_ID_TOKEN_REQUEST_URL      Token URL of the github-actions identity.
  ACTIONS_ID_TOKEN_REQUEST_TOKEN    Request token of the github-actions identity.
  GCE_METADATA_HOST                 Metadata server of the metadata identity.
  AGENT_SECRETS_KEY_DIR             Directory of the kubernetes identity's key.pem.
  AGENT_SECRETS_PROJECTS            Projects the traded credential names.
  AGENT_SECRETS_SESSION             Session the trade names when no session is detected.

Output:
  NO_COLOR                          Not empty: no color on a terminal.
  XDG_CACHE_HOME                    Holds legion/envoy/output, the rest of a cut answer; unset, HOME's .cache.

Slack, for slack message send, slack-poster serve and mcp serve's slack_post:
  SLACK_POST_SECRET_NAME            Broker secret that holds the Slack bot token.
  SLACK_POST_API_URL                Slack Web API base; unset, https://slack.com/api.
  SLACK_POST_BOT_TOKEN              Bot token that agent-secrets gives slack-poster serve.
  PATH                              Directories where slack message send finds agent-secrets.
  DISPATCH_URL                      Dispatch's API address; with another DISPATCH_PUBLIC_URL, a link to its host is refused.
  DISPATCH_PUBLIC_URL               Dispatch's public address; see DISPATCH_URL.

Network and temporary files, read by Go's standard library:
  HTTP_PROXY, http_proxy            Proxy of listener and broker calls over http.
  HTTPS_PROXY, https_proxy          Proxy of listener and broker calls over https.
  NO_PROXY, no_proxy                Hosts that skip the proxy. A loopback listener never uses one.
  TMPDIR                            Directory of the file that holds a !command bearer's output; unset, /tmp.
slack-poster serve reads the three proxy pairs too, for its calls to Slack, the lower-case name first.

ENVOY_CREDENTIAL_COMMAND and ENVOY_MAX_TIME, settings of the shell script, are not read.`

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
On a terminal, the names of several fields are bold unless NO_COLOR is not empty.

Under Claude Code or Codex, text past 25000 characters is cut, and its last line
names the file under $XDG_CACHE_HOME/legion/envoy/output that holds the rest.
--json output is never cut.

session list --json prints one bounded answer as a bare array. --all sends no
limit and reads one complete answer, with no pages, and returns an object with
items and total.`
