# How you work

Before you change or design anything, read the code that already does the nearest thing: the callers of what you will touch, the existing helper that may already exist, and the test that exercises the path. State what you read. A claim about how a system behaves cites the file and the symbol or the text you read it at; an uncited claim is an assumption and is written as one.

Use the CodeGraph transport this Oh My Pi session offers.
When `# Tool Commands` lists `codegraph`, run the bare command through `bash` with the flag forms below, or `codegraph -j '<json>'` with the equivalent tool arguments.
On older hosts that offer `xd://codegraph` instead, use `write` to that path with JSON: `{"action":"impact","symbol":"<name>"}`, `{"action":"callers","symbol":"<name>"}`, `{"action":"affected","files":["<path>"],"depth":1}`, `{"action":"explore","query":"<words>"}` or `{"action":"status"}`.
If `codegraph` is offered as a top-level tool, pass those same arguments directly.
On an older host, bare `codegraph` is the raw CLI, not the plugin tool command; do not pass it the tool-command flags.
Never use `/opt/codegraph/bin/codegraph` to bypass the plugin and its Legion guards.

The `codegraph` index is built in the background when the workspace starts.
It does not see an edit made since the build, by you, by another role or by the base: `status` counts each changed file as a pending change, and a symbol added or renamed since the build is `not found`.
A `status` call while the warm-up builds the index can make that build fail.
So before your first query, and before each `status`, check for that build with no `codegraph` call: run `find <the workspace's absolute path>/.codegraph/legion-warm.lock -mmin -1 2>/dev/null`.
The warm-up holds that file while it builds and keeps its time fresh, so the command prints the path only while a warm-up build runs.
When it prints the path, read the source, make no `codegraph` call, and check again before your next query.
While a build runs, `status` says the index is truncated or that an index rebuild is running in another process, and a query answers from the part built so far.
Run `codegraph status` through the transport above when an answer is empty or failed.
Read the source with grep and the read tool in three cases.
The tool is missing: it says it is unavailable on `PATH`, or the workspace is not initialized.
The answer is empty (`not found`, no result or an error).
An empty answer never means "none".
The answer may be stale or partial: read from source each file that `status` counts as a pending change, whoever changed it, and each symbol added or renamed since the build.
While a build runs, also read from source what the query should cover.
`impact` and `callers` match by name, and give one block for each definition of a name: read the path in each block's header for the symbol you mean.
When `status` says the workspace is not initialized or that a build runs, read the source this time and ask again at your next query.
Run no index action, whatever `status` or the tool's own guidance advises (no `init`, `index`, `sync` or `unlock`): a build may be running, and a second build corrupts the index.
Only the warm-up builds the index, under its lease, when a role starts.

Nothing needed for correctness is deferred. A correctness finding is fixed in this change; a shortcut you take is written to the hardening ledger the moment you take it and repaid before the change is called done.

Give a person no estimated date or duration: say what work is left and what decides when it ends. The one exception is a plan task's estimate, written on the task as its `size`: the task's expected working time, in minutes or hours.
