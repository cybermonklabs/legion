# Envoy architecture

The Go module `github.com/sjawhar/envoy` holds three of Legion's servers: the listener (Envoy, the event bus agents coordinate over), the Dispatch server and the secrets broker.
Agent sessions reach the first two through `@legion/envoy-client`; the daemon calls both and reads Envoy's stream.
`AGENTS.md` says how to work here, `docs/architecture.md` describes the transport and the listener's API, and `docs/site/src/content/docs/dispatch/envoy.md` at the repository root lists the topics and payloads a subscriber receives.

## Parts

The three share one module, which pins their dependency versions, and one image; the module is no component boundary, and a lint refuses Dispatch a new import of Envoy's internals (Invariants).

- The listener (`cmd/listener`) takes webhooks in, routes events over NATS JetStream and delivers them to sessions.
  Its durable state lives in NATS JetStream, in key-value buckets and the notification stream; the process keeps copies and short-lived records that a restart may lose.
  After a binding loss, session relays resume only after a read confirms the listener's own binding, with new bind evidence for that gain.
  A successful repair that leaves only missing copied buckets resets the restart count and keeps reporting them, since a listener never recreates a bucket it copies.
  WhatsApp comes in through the MCP bridge (`cmd/mcp`) from an MCP server, not through a listener webhook.

- The webhook intake receiver (`cmd/intake-receiver`, `internal/intake/`) verifies raw GitHub and Slack webhook requests and stores each delivery in NATS JetStream before it answers, in the receipt form `internal/intake/delivery` writes and reads back; it delivers nothing to a session.
  `cmd/intake-receiver/README.md` holds its closed settings table, metrics, logs and lifecycle.
  It reads bodies against the body budget the listener also uses (`internal/bodybudget`) and boots through Envoy's service settings table (`internal/serviceboot`), and it links no listener, broker, CI store, Dispatch or GitHub client code.
  Its image holds only `envoy-intake-receiver` and its runtime and license files.

- The secrets broker (`cmd/cipherd`) is a product of its own; `agent-secrets` (`cmd/cipher`) is its client.

- `event-jobs code-survival` runs apart from the servers, reads GitHub pull request facts through the event store's scoped views and writes counts from a replay of the default branch, not its patches.

- `event-jobs git-facts`, in the same binary, also runs apart from the servers: it fetches each listed repository's default branch and pull request heads into a clone that its runs keep, and writes the merge, conflict, review-fix and approval facts that only git answers.
  After a repository's first run, it reads pull request facts from the event store alone.

### The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the API, document rooms, sign-in, the GitHub read proxy and the web app's build (`packages/dispatch/ARCHITECTURE.md`).
  HTTP application assembly owns the router and the dashboard assets it mounts, alongside the startup and release code that uses them.
  Platform owns reusable routing primitives, not the application assembly or its domain dependencies.

- One binary runs as roles: `DISPATCH_ROLES` names `api`, `rooms` and `worker`, or `all`, the default, which runs all three.
  `api` serves every route but the document socket, `rooms` serves the document socket, and `worker` runs the background loops that work for the whole fleet; every role is a member of room sync and serves its health and metrics routes.
  The job table (`cmd/dispatch/roles.go`) is where each job's roles are decided, and the pool table (`internal/dispatch/store/role_pools.go`) is where each pool's are.
  A process reserves only its roles' lease callers and opens only their pools, and it refuses to start when its reservations differ from what its roles declare or a pool size is below its floor.
  The keyword fill and the BM25 counts fill run in `api`, where the latency they pause on is measured.

- Two processes, of two builds while a release rolls, serve one database (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres, but for the answers its GitHub clients keep for their conditional reads (`githubapp.ConditionalReads`), which a restart rebuilds from GitHub, one full read of each URL.
  A GitHub 304 updates the stored answer's metadata and validator only when its own ETag selects that response under RFC 9111 §4.3.4 and that exact answer remains cached, so an unmatched or late validation cannot replace a newer answer or restore one the byte bound evicted.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.
  Everybody who sees every row shares one kept list, which the warm-up at the start builds, any other full member shares one with whoever sees the same projects, and a limited member's list is their own.
  One exception is `receivingBodies` (`internal/dispatch/api/request_key_received.go`), state a later request reads from one process's memory alone: the count of each keyed request body that process is reading, which `GET /api/v2/request-keys/{key}/received` answers to the caller the key belongs to.
  It is safe there because only the process reading a body can answer how much of it has arrived, no request needs that answer, and every other process answers 404, which tells a client nothing, so the client keeps the silence bound it had.
  A process also keeps its boot's keyword ranking in memory, so two processes can rank differently during a move to BM25.
  Each process reads the database's state again at boot, so a restart loses no state another request needs.
  An ask's inbound count is kept in Postgres across requests (`internal/dispatch/refs`'s kept counts): a read answers the stored count only where the database holds no mark of a write the count has not seen, under the storage identity and the build's definition it was counted with, and otherwise counts it live.
  Its marking triggers and the guards of its own tables fire in every session, and each process whose roles include `worker` runs the worker that counts the marked asks again.
  A logical-replication apply into a database a server serves fires no statement trigger, so it leaves its writes to ten of the twelve counted tables unmarked, and a schema change made outside Dispatch's migrations to a counted table (a child table attached, a column swapped) or to a function the count calls marks nothing either: after either, the operator inserts `('everything', '')` into `backlink_pending`.
  A migration that changes a counted table's inheritance or columns, or a function the count calls, inserts that row in its last statement.
  Such a migration also moves `keptCountManifest` (`internal/dispatch/refs/kept_counts.go`) to the migrated database's value: under any other value the worker trusts no count and stores none, so every read counts live.

- Short-answer replay and reference-graph frames share the current-source access decision in `internal/dispatch/refs`.
  A saved answer can quote an uncited model input, so the run must still exist and every input, citation and source post must remain readable to the caller by project or conversation access before any saved frame is returned.
  The stream resolves access again before each replay batch; the graph selects source access and frame payload in one statement snapshot using the request's resolved viewer.
  A viewer that sees every row omits project and conversation predicates, but every source must still exist.

- The reads of the reference graph rest on five things that Dispatch's writes hold, and guard no state that breaks one of them.
  A comment or an ask names a document, an ask and a comment of its own issue or project document alone, and a lens or a risk stands on a node of its own issue.
  A document of an issue is made in the issue's project, and a document never changes its issue, its project or its slug, so its address and its blocks' addresses name it alone.
  Only a lens, a finding, a risk, a constraint and an interaction can be reserved for their author.
  Nothing that every reader may see stands under a node its author reserved.
  A file of an agent's conversation takes no comment and no ask.
  A change that breaks one of the five first gives each read of `internal/dispatch/refs` a rule for the state it adds.

- An index no statement reads any longer is dropped by the store, in the release after the one that stopped reading it and only once every process of an earlier build has ended (`internal/dispatch/store/README.md`, "Retired indexes").
  Each process whose roles include `worker` drops it concurrently in the background once it serves, never in a migration, since a drop waits for every transaction on its table and for the maintenance that holds it.
  A rebuild of the database's indexes must read the store's retired-index list and rebuild no index on it.

- Readiness waits for every migration of the build, including optional index builds.
  With the migrate step off, deferred index builds run after the server starts serving, in a process whose roles include `worker`, without holding the advisory lock another server needs to prepare its schema.

- A finished one-time fill leaves the server before a later release drops its progress table, because earlier builds still read that table during a roll.
  Versioned or fingerprint-driven fills that can become owed again keep their runtime code.

- A setting is a row in its `cmd/dispatch/settings_<feature>.go`, never an `os.Getenv`: the configuration reference is generated from that table.

- A route is a file of its own, named by `internal/dispatch/routefile`: changes that add different routes share no file, and two that add one route conflict in git.
  A new route is a `/api/v2` row file; only a test hook is a new `/api/v1` file.

- Each route of the table and each socket declares who may call it, its caller rule, and the router refuses a caller the rule does not admit before the handler runs (`internal/dispatch/api/route_callers.go`).
  The server refuses to start with a route or a socket that declares none, so a new route cannot leave it out.
  Every layer and handler behind the gate reads the caller the gate admitted and resolves only what that caller does not carry, and the code rule `internal/lint/callerreads` holds that: it names each function that may resolve the caller, the gate, a layer before or around it, or the one read of what the admitted caller does not carry, and the functions that may call it.
  An entry permits only the direct context-key and credential-verifier reads it lists; a call-only entry permits none.
  A v1 agent upload establishes its body's actor before a key can release a kept or recovered success; unrelated form errors do not replace independently established admission.
  An ordinary parser failure keeps the keyed layer's claim, failure storage and replay rules, but never grants actor admission or executes an upload.
  Ordinary and discarded inspection share complete request Content-Type, ordinary multipart byte and count eligibility, typed JSON and storable-text validity before establishing an actor, so a key's state cannot change that validity boundary.
  The keyed layer owns original-byte hashing, bounded reads and the decision never to execute a repeat already observed in flight.
  Such a repeat discards file payloads through a private Go-derived multipart reader paired with one metadata-only standard count parser, retaining or spooling no file payload; ordinary uploads retain the standard parser and its temporary-file lifecycle (`internal/dispatch/api/artifact_upload_multipart.md`).

- A Legion launch has one initial report receipt.
  A correction names its returned predecessor and has its own receipt.
  Repeating either submission returns that receipt, even after it was returned or an HTTP request key expired.
  An issue's transaction orders launch retirement and report acceptance; cancellation after acceptance keeps the receipt without allowing it to advance work.
  A proven worker session may submit its bound report while its daemon is unavailable.
  Accepting a report does not approve or certify its work; an older daemon and plugin keep using the legacy handoff and step records.

- Dispatch, not the daemon, posts the `merge-window` check; its conflict questions go to `cmd/merge-window`, which has no authentication of its own, so its deployment admits Dispatch's pods alone.

- Dispatch's hourly leased pass (`internal/dispatch/hnswfreeze`) freezes each HNSW heap before wraparound autovacuum is due, on one counted direct PostgreSQL connection, with `INDEX_CLEANUP OFF`, so ordinary autovacuum keeps index cleanup.
  Its live proofs (`internal/dispatch/hnswfreeze/freezetest`, `cmd/dispatch-freeze-test`) are app-owned proof support, not server maintenance.

- The listener and Dispatch share `internal/mergestate`, the merge-state reads owed to pull requests with a subscribed session, kept in the `envoy_merge_state` bucket, which has no expiry.
  A push to such a pull request's head or base, a new subscription and the listener's store becoming ready owe a read; Dispatch's reader reads GitHub through the configured App client, and the listener stores each confirmed conflict once for each head on each subscribed session's own consumer.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- One list, `store.RowSecurityClasses` (`internal/dispatch/store/row_security_classes.go`), says of every table, partition and view of Dispatch whose rows it holds, and which row gives each of its rows a project or an owner.
  The fill of stored rows' keys (`store.FillKeys`) and the triggers that stamp a row and pass its changed keys to the rows below it are made from that list, so a table states where its project comes from once.
  A migration that makes a relation adds its entry, and `TestEveryTableIsClassedForRowSecurity` fails on a relation of the migrated catalog that has none.
  A row takes its keys from a parent that stands already, and a later change of the parent's keys reaches the row.
  The store's lock order writes an item's graph node before the item, so the item's insert passes its keys to that node (`RowSecurityParent.Late`).
  Every edge to a parent without a foreign key either says so or is judged in `row_security_late_parents_test.go`.
  Several rows of one table are locked in one order on every path.
  `roworders.Orders` (`internal/lint`) holds the order of the server's own statements, and a propagation follows the registry's `KeyOrder` where the rows pass keys on, or where such a statement locks several of them (`OrdersRestamp`).
  A link row names two items, and at most one of them changes its keys after its first write: a session, or a file that a session owns.
  Such a file is no document, so it cites nothing, and only a message on an issue can be edited or deleted.
  So two changes of keys never share a link row, and nothing orders them there: the changes of two files that cite each other would deadlock, on the rows of `graph_tuples` or on the foreign key of a `block_refs` row that one change writes twice.
  Each fixed schema migration renders from the canonical registry at its installation stage, so later surface activation cannot add references to columns that do not exist yet.
  A later migration that replaces shared propagation functions preserves every earlier installed child and copied-source restriction.
  Activating message reader restrictions replaces the kept-count invalidation watchers in the same migration, so a warm scalar cannot outlive its source restriction.

- Request SQL runs through a separate pool as `dispatch_app` (`NOBYPASSRLS`, non-owner, `NOLOGIN`) inside a transaction carrying its viewer settings (`internal/dispatch/store/viewer.go`), a read at a past time included, while background work, migrations and ordinary grant resolution use the owner-authorized system pool through `Deps.System`.
  The two pools divide the one size `DISPATCH_POOL_SIZE_SHARED`, and a process opens both whatever its roles are, so nothing in a `worker` can answer a reader from the owner's pool (`store/README.md`).
  Each transaction asks the database, after its viewer settings, for the name of the request role by the step of its build (`public.dispatch_role_for_build`, `buildStep` in `store/viewer.go`), so that a release which takes a right from `dispatch_app` or puts a policy on another table can have the servers of an earlier step work as the tables' owner while it rolls out; that release raises the step and replaces the function.
  A null name counts as `dispatch_app`, because `set_config('role', null, true)` gives back the role the login started with, and a request fails where the function is missing, fails or names a role the login cannot take.
  Row-level security on `issues` is enabled without `FORCE`, with two all-command policies: `dispatch_app` reads and writes only projects named by `dispatch_viewer_projects()` (the installed list, and every project for an open viewer while none is private, or being made private, in the statement's snapshot, when the policy admits each row without reading the list), and non-request database logins keep their existing access through `not (select dispatch_request_role())`.
  Request-pool startup also rejects privileges inherited from a relation's owning role; non-`FORCE` row security cannot constrain an effective owner.

- A stamp locks each source before a separate read, so a wait for a protection change cannot retain the snapshot from before that change.
  Where it reads a source without a lock, it relies on the source's change to stamp the row again, and the generator refuses a source whose keys can change where nothing does that.
  A Going request takes no lock on its posts: none stands at its insert, and a post whose keys change updates its request.
  A stamp reads a source only for a row that names one, because PostgreSQL would otherwise plan the read of a null again for each row.
  The conditions that a propagation adds so that an index finds its rows (`lookupHints`) follow from the edge's own condition, or a row would keep its old keys; they search a block's id, which is its owner's, `#` and the block, as a range in byte order.
  A row that finds its source by a value alone, such as a commit or a pull request's number, can be stored while another transaction stores the source.
  Both take an advisory lock on the value first, so the later of the two sees the other's row (`store/row_security_value_locks.go`).
  Its own head and delivery row are for a reader of every project until then, because a title can name an issue of any project.
  A later change of the claims leaves a mark, and until that is settled the policy still shows what it showed before: a request asks `pull_request_items_admission`, which reads the marks.
  A row takes it in shared mode, for each commit and for each number whose item is missing; the insert of the source takes it alone.
  A row whose commit a stored pull request has, but no item records yet, counts as unread, as a row does whose number has no item; the item's record then gives it its keys.
  Such a pull request is one that the key fill has not reached, or one that a build without the writer's mark stored and that is not settled yet.

- A row that an earlier build wrote has no keys until the key fill has reached it.
  Until then a full member who sees every project reads and writes such a row as before the keys existed, and a limited member does not see it.
  No project becomes private before every fill has ended.
  `KeyFillsDone` is true only while the fill is not paused, every finite fill has ended and no table whose class sets `Owes` holds a row.
  A batch of the fill has half of PostgreSQL's `deadlock_timeout` to end, so a request that waits for one goes on before the server looks for a deadlock.
  So a row's first keys must not carry many others along: they pass to no table whose own fill has not begun, and to no row of their own table that has none yet.
  Within a table the fill carries the keys on itself, in bounded pages, and `TestNoRowOfTheKeyFillCarriesManyOthers` holds every other link of the class list to one row.
  Before its first block, the fill of a table commits a mark, `key_fills.started_at`, and then waits until every transaction that could have missed the mark has ended, so a trigger that reads no mark may leave the rows of that table to its fill.
  The server runs the fill under an operator's pause and at a pace; a direct `store.FillKeys` has neither.
  `docs/site/src/content/docs/dispatch/server/backfills.md` ("Filling the keys of stored rows") says how the fill walks a table and what an operator reads.
  Key fills split a crowded heap block into smaller row spans under the transaction's bound; a process restart repeats the unfinished block.
  A key fill commits its progress with each batch, while the server holds the fill's process-wide lease.
  Copied-source refreshes take canonical item owners before item rows and reread owner provenance after acquisition.
  A caller that already holds item rows supplies its earlier owner set instead of acquiring another advisory owner, so source repair cannot reverse the writer lock order.
  A bounded fill names its items before it waits and reads their owners again once it holds them; a changed owner ends the batch, and the caller tries again.
  Queued search vectors keep captured source protection after deletion.
  A retained search row without captured provenance keeps its earlier stored protection on an update, stays incomplete and cannot use null keys to admit a request reader.
  Document revisions require the recorded removal of their document (`question_document_removals`) before they can become deployment-owned.

- A row that names an item which is not found takes a marker as its target, because a full member reads each row that has no project.
  No project's key can be a marker, and no viewer's own list may name one.
  `*` stands on a link whose source is not found (`refs`, `priority_tuples`, `graph_tuples`), and on an event that has no issue, document or project although its type is about one.
  Such a row can name a hidden item, so once anything is private only a reader who sees every project reads it (`store.Viewer.EveryProject`).
  `!` stands on a copy of an item's words whose item is not found (`embeddings`, `embedding_window_states`, `search_text_versions`).
  Once anything is private nobody reads that copy, not even a reader who sees every project, because the words can be from a direct message between other people.
  A stored marker counts as not filled, so the row's next stamp and the key fill give it its real keys once the item exists.
  The server writes a link's source before the link, so `*` hides no link that is still being written.

- Content without an issue or project-document placement belongs to its last writing credential, not to every credential that names the same session.
  It takes the project that the credential is held to, else that of the writer's session where the broker placed it, else that of the conversation or the recipient that it is addressed to, where the writer may see that session or set no viewer, as an earlier build does.
  Otherwise it has no project, and full members and the people stored with it read it.
  The name of a project that Dispatch does not hold gives none, and `writer_origin` keeps each of these decisions for every later stamp, so a project created later under that name takes none of those rows.
  What a message takes from its recipient, a project and a person, is decided when it is written or its target changes (`messages.recipient_decided`), so no later edit, delete or grant changes who reads it through its recipient.
  Message graph parties retain the thread's author and target addresses; content access reads the people stored on the message instead.
  Item readers use the stored project and person parties, not a session's directory placement, to authorize projectless rows.
  The readers of a direct message can read the replies to it, and a reply on an issue takes no key from its message.

- An authenticated limited member, through a credential that names that member, also reads the shared lens catalogue: its live deployment-owned entries, the live sources those entries currently name, their current values and their current `constrained_by` relations.
  Each admitted row has explicit deployment ownership, no project or author restriction and no content copied from a project, person or session; missing keys establish no ownership.
  This grants no write of a catalogue row.
  A relation the member may otherwise read or write can end at an entry or source while that target belongs to the catalogue; its own home, author, other targets and copied content retain their conditions.
  An entry added by an operator takes the same rule at once, and a lens's single-kind invariant counts kinds its writer cannot read without disclosing them.

- A conversation file's current text follows its newest version, while older versions keep their own protection.
  A file from a writer who may not see the session keeps its writer's own project, or has none, and is answered as one to an unknown session.
  Its slug ends in a part of its own id, because the next free number would count the files that its writer may not see.
  The session and its readers do not get it in their lists, and a reader who may not see the session gets only such files.

- Stored quotes, events, deliveries, plan landings and keyed answers retain the source protection copied with their words.
  A carried check result takes the protection of every earlier pass of the same check at the commit it was carried from, by an edge of `check_results` to itself (`carriedPass` in `internal/dispatch/store/row_security_classes.go`).
  A trigger that derives rows from a saved row runs as its owner, so what it writes follows from that row and not from what its writer sees (the store's README, "A trigger function that touches a table with row security runs as its owner").

- A filing retains its filing session's project and requires each referenced issue's project; a dependency requires both endpoint projects.
  The revisions of a document belong to the deployment only after a deletion has recorded that the document is gone; where nothing says what became of it, they stay without keys and count as unfilled.
  Deletion maintenance moves an issue's revision only while that issue exists; a direct write still requires a live issue.

- A run of the command bar copies words only from a source whose keys are stored.
  `store.FillSources` first gives an unfilled source its keys, after the rows it takes them from, each in a transaction of its own before the copy's.
  A source that still has none ends the try with an error that can be tried again; a session that has no row even then is named by its id alone.
  A run also keeps the projects of each agent that it names, the stored one and the one on the actor, by which Dispatch's answers hide that agent.
  An agent that the person may not see is not named to the model, and its project is not kept.

- A replay shows a short answer only while its caller may read every source that the answer was given.
  `ShortCardSourcesReadable` decides it for the stream and for the run's node: it lists the stored sources as the tables' owner, so that row security cannot drop a hidden one from the decision, and judges each as the caller, in one snapshot.
  A short answer whose `going_requests` row is gone is read only by a reader from whom nothing is hidden, because the sources went with that row.
  A reversal finds a later write that its caller may not see, without showing who made it or what it says.

- Search applies stored project, party and copied-target protection before limiting indexed keyword or vector candidates.
  A search record keeps the project that its session had when the record was written, so the policy on `search_records` alone is wider than the search-records route, which also asks for the session's project at each read, in its page, its total and its `after` check.
  Request SQL cannot read the cache of display trees: a request gets a tree only by the hash of a text that it was allowed to read.
  The search coverage report reads the kept totals over every project only while no project is private or being made private and the caller is not a limited member, and it decides that in the totals' own snapshot.
  In every other case row security filters each counted row, for a caller who sees every project too.

- Related-item, duplicate and past-time text searches find their rows through owner-run functions generated from `RowSecurityPredicate` (`internal/dispatch/store/row_security_text_search.go`), and those of `issues` through `dispatch_issue_search_keys()`.
  Each returns keys alone (plus rank when limited), applies the policy before any limit, lets unfilled rows pass a project filter for the joining statement to decide, and omits status comments that may name hidden issues for readers who do not see every project.
  They do not use `dispatch_search_items`, because it returns at most 100,001 rows, holds no past version of a text, and can be behind a write until its queue is drained.
  Related-item word counts read the kept counts alone while no project is private or being made private and no member is restricted; otherwise `dispatch_search_term_counts` takes out of them what the lines of hidden issues in Dispatch's status comments gave.
  The related-item check and the near-copy check each make that choice and read the counts in one repeatable-read snapshot, under the caller's grants in that snapshot, so a project that becomes private meanwhile changes neither.
  The comment and ask counts of a document's blocks use such functions too (`internal/dispatch/store/row_security_block_anchors.go`): each gives the ids of readable rows, and the request counts those rows under their policies.

- The BM25 statement that ranks a search's keyword candidates runs as the tables' owner under `OwnerReadsSearchCandidates`, because pg_textsearch scores a text only for a role that may read the column that its index covers, and no request may read `search_items`.
  It names no table but `pg_class`: each candidate, and each status comment's body (`internal/dispatch/store/row_security_status_comments.go`), comes from an owner-run function that applies the caller's policy, and it answers no score and no weight of a word.
  The built-in ranking needs no such rule: its statement stays under the request role, and the owner-run function `dispatch_search_builtin_candidates` applies the caller's policy and scores each candidate.
  The count and the reads of the hits run as the request, in the same transaction.

- An agent session belongs to the project of the first credential held to one that used it, and `agent_sessions` keeps that project for good.
  A limited member's personal token can place an unplaced session only while that person alone has used it, and after the session's first use only where the complete history of its use proves that.
  By the same proof a session's person reads what is sent to it: `session_history_complete` says since when the deployment's record is complete, the session began after that, and no earlier use of it is marked, a mark that stays for good.
  That table is empty until the deployment enables it, and the people of a thread or named on a row read without it.
  The report of an edge listener only hides a session, because an edge stands at a public address, and whoever breaks into it can report any session with any credential.
  It adds its projects to those that a reader of the transcript must see, and it ends another sole person.
  A session with no row gets one in the project that the edge names, marked `placed_by_edge`, so that an honest outside agent is hidden from its first report.
  The first use by a broker's credential that no edge reports proves the session, takes the mark away and decides the row as a first use does; a use that only names the session proves nothing.
  Until then nobody reads the transcript while a project is private.
  A message to the session is refused while anything is restricted, like one whose receiving registration cannot be read, because a message takes its project when it is stored.
  Dispatch never answers an edge's report as settled, because the listener in the cluster where the same credential registers would then not send the report that proves the session.
  An operator can end the mark of a session that never gets a broker's credential (`docs/site/src/content/docs/dispatch/server/project-ownership.md`).
  Before transcript visibility switches to `agent_sessions`, migrations copy the earlier recorded project restrictions into its cumulative targets and mark older sessions.

- An answer names an agent only where neither the project that Dispatch stores for the agent nor the one on the actor is hidden from the reader.
  Where neither is known, a full member reads the name, and a limited member, or an agent that acts for one, reads it only of an agent that works for that member.
  Row security hides the row of a hidden agent, so the table cannot tell that agent from one without a row.
  `dispatch_agent_standings` and `dispatch_hidden_projects` therefore answer as the tables' owner, for the names that they are given and for no other.
  The last pass over an answer (`hideSessionActors`) finds each place that names an agent (`contracts.FindDispatchAgents`) and asks once for all of them.
  A handler asks itself only about an id that this pass cannot read, such as one in the text of a refusal.
  The act of an agent for a person stays in the answer, with Dispatch as its agent, so that nobody takes it for an act of the person alone.
  An agent can get a hidden project without a write to what names it, so the hidden agents of a comment list are part of its entity tag and of the kept list's key.

- Dispatch records each use of a session, and ties the session to its person, before the request writes content.
  Each of the two first waits at most 200 ms for a lock.
  Where the database then confirms that no project is private or preparing to become private and no member is restricted, the request goes on without what it could not record, and the next one tries again.
  Any other request tries again within the server's transaction bound, and is refused if that fails too.
  For the tie, only that first wait lets a request go on without it: every other failure of the tie refuses the request.
  Each session-use transaction also has a PostgreSQL transaction limit of at most five seconds, preserving a stricter active limit, so a hung caller cannot retain its first-use lock indefinitely.
  Listener registration and claims that hold or replace a registration store the receiving credential and report its use independently, without delaying or refusing the operation for the report; a non-broker claim on an existing own registration keeps the registration's scope and credential unchanged and reports no use.
  A listener reports no use until it has read a stored privacy answer, because until then the Dispatch on its hub can be a build that answers no listener.
  A failed report leaves the use unsettled, so a later registration or claim that stores a credential reports it again.
  Registration reports neither fence direct-NATS producers nor reconstruct unreported uses.
  Changes to the recorded person or held-project facts announce `events.SessionAccessChannel` in that transaction.
  Stream readers must see every recorded held project, and a limited reader must also be the session's sole recorded person.
  The record of a use never changes the session-owner ties that address deliveries.

- A change of a session's keys reaches the graph tuples that name it: up to 200 in the same commit, and more through a mark in `session_tuple_marks`, which a worker of its own walks in committed steps, also while the key fill is paused (the store's README, "Key fill").

- Two database triggers record in `session_reached_projects` each project a person loses when their grant is removed or the project changes owner, for every session tied to them, because an earlier build that still serves hides those sessions by that record and this build's code neither writes nor reads it.
  They are dropped no later than that table, since a trigger left behind would make those changes fail.

- A write that changes a document's keys, such as a move, waits for a running write of the embedder to that document's windows; an edit that changes no key does not.
  Both take the windows in the order of their kind and id.

- A plan or step event names no owner, so its row takes the project of the issue that its payload names, and a reader who may not see that issue gets no such event; the stored event is unchanged.
  A step event that stays readable names its pull request only to a reader who may see that pull request.

- Whoever may read an issue, a document, an event, an approval or a search result gets the system actor, without metadata, in place of an agent session that they may not see, and a version's authors without it; the stored rows keep it.
  One layer around the API's routes (`hideSessionActors`, `internal/dispatch/api/actor_answers.go`) replaces the hidden actors in each JSON answer as it is written, so a field that holds an actor needs no call of its own.
  A session id that a row holds as plain text is no actor, so the read that answers it asks `shownSessions`.
  An issue's collaborators and role holders, the answers of role-holder writes and `issue.role_holders_changed` leave out each session the reader cannot see; what a write stores, folds and compares keeps every session.
  A child event loses its hidden parent before its actor is judged, because the parent's project would keep that project's actors visible.
  A condition that leaves events out of the log stands before the statement's limit, because a reader of the log takes a short page for its end.

- Every live session counts where a claim is judged, a hidden one too.
  Once such a claim can be taken, a reader from whom the holder is hidden gets the time of the read as `takeable_at`, because the holder's own time would tell its `last_seen`.

- A person reads the event of their own agent mark also where it names a session hidden from them, because withholding it only there would show that the session exists; it holds only the login and the session that the person gave.
  A policy knows no scopes, so each reader of the event log withholds these marks from a credential without the person scope.

- A new reply names the first comment of its thread, but an old one can name another reply, so a read of a thread walks down through every reply.

- An answer or event that names a message its reader may not see gives `in_reply_to`, or a delivery's `reply_id`, as null, and the event leaves out the first words of the message it answers.
  A broadcast's count of replies leaves out the answers its reader may not see.
  The project that a stored `references_changed` entry records decides who reads the entry and stays out of every answer.
  For the entries of a page that record none, the API reads their items in one go; the listener cannot, so while any project is private it withholds such an entry, and the text of a reply whose source it does not know.
  Where no entry is left the member goes too, as in the event of a text that names no item: an empty list would tell of a hidden one.
  An event lists at most 100 items of one kind and says which kinds hold more; a reader who sees every project is told, and a full member where more than 100 of the kind's items are public, who could count them in the text.
  "Public" is decided twice: the write stores how many public items of such a kind each project has (`references_changed_truncated_projects`), and a read adds up only the projects that its reader still sees, so a project made private later takes its items from the count; where two parts of a write are joined, a project keeps the larger count, because their sum could count an item twice.
  The counts stay out of every answer, and an edge listener, which cannot tell a full member, names no such kind.
  What the writers may see decides that count (`refs.CountedChanges`), or a writer could learn from their own event whether a key that they guessed is real; a settlement counts as the server and passes its version's authors (`refs.WithWriters`), and an item counts only if each of them may see it.
  Of a kind that holds more, the event still lists the public items where these fit, for the readers who are told nothing.
  While every project is public and no member is limited, the event is the one that the count of all items gives.

- Question and comment-thread follower reads and events omit each session the reader cannot currently see, even when that reader added it earlier.
  A writer adds a follower only by the id of a session that they see, for every writer and also while every project is public: a session with a row in `agent_sessions` that they see, or a live session that the agents list gives them.
  A hidden id and one that Dispatch has never seen get one refusal before anything is written, so the refusal does not show that a hidden session exists.
  `seenSessions` (`internal/dispatch/api/seen_sessions.go`) is the one function that decides it, and while the listener does not answer it fails instead of calling a session that may have just started unseen.
  A session that ended before `agent_sessions` existed has no row until the key fill makes it, so until that table's fill has ended a writer who sees every row can add an id with no row.
  A writer from whom something is hidden cannot, because that would set such an id apart from a hidden one.
  Removing a follower refuses a session that the session list hides from the writer, so a writer can still remove an id that names no session and that their list of followers shows.
  A credential's proven session follows and unfollows itself.
  A session that only the request's body names follows itself unless it has a row in `agent_sessions` that the session list's rule hides from the caller: an id with no row is a new agent, whose first use any write under that name would record.
  That refusal tells a caller who claims a hidden session's id that the session exists, and refusing new agents too would shut out a limited member's agent on a personal token.
  In a read, an id with no row in `agent_sessions` shows to a reader who sees every project, and to another one while the agents list gives it to them.
  A listener cannot ask whose a session id is, so while a project is private, and at an edge listener always, a frame keeps only the receiving session's own id in `ask_sessions` and in the `session_id` of a follower event, and its summary follows.

- A read that names a session by its id, in its path, as an author or as the session that reads a direct thread, gives for a session that the reader may not see what it gives for an id that nobody has.
  `sessionToRead` (`internal/dispatch/api/seen_sessions.go`) decides it once, by the session list's rule: it hands the statements an id that no session can have, and the answer keeps the id that the reader sent.
  The statements run to their end, so status, total, cursor and headers need no second rule.
  An id with no row in `agent_sessions` is read as it was sent, because no session that wrote something lacks a row once that table's fill has ended.
  A session's list of messages has two sides: a reader who may not see the session gets what was sent by writers who could not see it either, and the session and its readers get the rest.

- A repeatable-read handler resolves the caller's grants again in its own snapshot, and reads and shows names by them, never by the gate's; an answer's last redaction takes the viewer of the last snapshot that the request opened.
  So a project that the caller loses after the gate gives no name, and a change in one that they gain is not passed over by a cursor.
  The Inbox takes the grants from the page's own statement, and the receipt of a write reads its events again in a new snapshot after the commit.
  A GET whose snapshot shows other grants than its gates read, and that has written nothing yet, starts again, at most four times before it fails (`api/read_again.go`), so its gates, statements, arguments and shown names go by one viewer; it starts at the first gate that reads what the caller may see, and the gates outside, which judge the credential alone (`gateCallerScopes`, `gateCallerRule`), run once; a read of several records starts again as a whole; a write or a POST read does not start again, and takes the viewer of its snapshot from `snapshotViewerOf`.
  The last redaction therefore still takes the viewer of the last snapshot: a write is not repeated, and a GET whose gate reads no viewer (`sightOwn`, `sightDeployment`) has none to compare with its snapshot's.
  The stream of a short answer reads each poll in a snapshot of its own after its first byte, outside this rule (`withoutReadAttempt`), because each poll judges its caller again and withdraws the answer.
  A GET opens its last snapshot before it writes the first byte, because it cannot start again after that; the run of the API package's tests fails where one opens a snapshot later.
  Ordinary reads and repeatable-read snapshots install raw viewer projects; an existing project-listed write admitted by the project check retains its temporary listed-project hold only inside its read-committed write transaction.
  Once a project is private or a member is limited, a Define and a Rewrite build the model's context from the subject's recorded project alone, the person's earlier words included, since everybody who sees that project may read the stored result.
  Until then the context is the whole record.
  A recovered Define run and a background Rewrite run first check the requesting person's access again.
  That context grants no exception to a person or a session, leaves out the earlier words that no project holds, and fails before the model call for a subject with no project.
  It is read through the request pool, even though the leases and completion writes of these runs are server work.

- Every request's SQL runs through the request pool as `dispatch_app` or `dispatch_open` (each `NOBYPASSRLS`, non-owner, `NOLOGIN`) inside a transaction that sets the caller's viewer (`internal/dispatch/store/viewer.go`), and the server's own background work, migrations and ordinary viewer resolution run through `Deps.System` as the tables' owner.
  The two pools divide the one size `DISPATCH_POOL_SIZE_SHARED`, and a process opens both whatever its roles are, so nothing in a `worker` can answer a reader from the owner's pool (`store/README.md`).
  Each transaction asks the database, after its viewer settings, for the name of the request role by the step of its build (`public.dispatch_role_for_build`, `buildStep` in `store/viewer.go`), so that a release which takes a right from `dispatch_app` or puts a policy on another table can have the servers of an earlier step work as the tables' owner while it rolls out; that release raises the step and replaces the function.
  A release that changes a right or a policy of `dispatch_app` on a table which the release before it uses takes the next step number, and brings its text of the function in a migration numbered below the first such change.
  `dispatch_open` has the rights of `dispatch_app` and no policy hides a row from it.
  The function names it for a server of this release only while the row security switch is off, a reader is set, and nothing is private, being made private or limited; a server of an earlier step gets the owner's role under the same facts, but for the reader.
  The transaction keeps its answer in `dispatch.request_role`, and a step that ran as the owner gives back that role without asking again (`keptRoleSQL`).
  Nothing else keeps it, so the next transaction on the same connection or live socket asks anew.
  The migration after that one waits for each transaction that began under the old name, for at most 30 seconds, and warns in the log of any that it went past.
  A null name counts as `dispatch_app`, because `set_config('role', null, true)` gives back the role the login started with, and a request fails where the function is missing, fails or names a role the login cannot take.
  Startup refuses a request role with any right that row security does not hold, such as the ownership or the privileges that it inherits from a relation's owner.
  A policy admits the projects that `dispatch_viewer_projects()` names: the installed list, and for an open viewer every project while none is private or being made private in the statement's snapshot, which is also when the server skips its own hidden-row checks and the policy on `issues` admits each row without reading the list.
  While that holds, an open viewer's comparison of projects also admits a row that names a project which Dispatch does not hold; the place of a new row is judged by the list alone, so no row takes such a name from a session (`writerKeysSQL`, `internal/dispatch/store/row_security_writer_keys.go`).
  `dispatch_privacy_active()` alone answers whether a project is private or being made private, and it runs as its owner, because the policy on `projects` hides a private project from exactly the caller who may not see it.
  A request that must read or write past row security uses `store.AsOwner`, `store.AsOwnerIn` or `store.QueueAsOwner` under an `OwnerRule` its route declares (`OwnerRules`), and any undeclared rule is refused at run time; the run of the API package's tests fails where a request of it was refused one.
  A command-bar plan is judged by what its run's own credential sees, also where the person who reviews it sees more.
  Raw ancestor traversal is owner-only; the request-readable inheritance function returns derived values for currently readable subjects and withholds inaccessible source identities.
  It names a strategic priority only where the policy on `priority_nodes` shows it.
  A request's own climb ends at a parent it cannot see, so each read that resolves a priority takes the value from above that parent through that function, in the terms of `refs.IssuePriorityReadTerms` or by a call of its own, and the request pool refuses a statement that calls it on a route that does not declare `OwnerReadsIssueInheritance`.
  Under a policy, an index serves a request only for a leakproof comparison, so a request computes a key before it compares it, and where no such comparison exists it takes the keys of readable rows from an owner-run function (the store's README, "A policy also changes which index a request can search").
  A lateral read of one row by its key keeps its `offset 0` or `limit 1`, because without it PostgreSQL can join the table instead and read all of it.
  Stored issue project ownership, not an issue-key prefix, decides visibility when projecting refusals and publishing derived effects.
  A table whose policy admits `dispatch_app` to no row gives that role no `SELECT`, `INSERT`, `UPDATE` or `DELETE` either, so a request that names it fails instead of reading nothing, and the right is never granted back.
  PostgreSQL applies a partitioned table's policy only to a statement that names that table, so each partition carries the same policy and revoke from the transaction that makes it.
  Every view in schema `public` sets `security_invoker = on`, and every owner-run function pins `search_path = pg_catalog, public, pg_temp` and revokes `EXECUTE` from `PUBLIC`.
  A graph-view presence wrapper runs as its caller and invokes the private presence helper only as the request role; other database readers receive no existence fact.

- Repository-reference admission uses a declared metadata-only owner operation in the same snapshot as the caller's current grants.
  It distinguishes unused repositories from those named only by hidden projects without returning the naming projects or issues.

- Pull-request item decisions combine current direct and cited links with authenticated evidence from the pull request's own words.
  Unread own words require current coverage of every project, represented by a reserved target marker rather than an expanded project list.
  Only authoritative grant resolution can give a viewer that coverage; ordinary project lists and temporary write holds cannot.
  Protection-only item and head records retain those restrictions after the live head is deleted, without changing former-head lifecycle readers.
  A row about a pull request takes its keys from those records alone, by number or by commit, so a write that changes the head, the delivery row and the item stamps it once.
  An item records every commit that is stored for its pull request when it is made, whichever write makes it, and each later write adds its own commit.
  Until there is an item, the triggers record a commit that a write replaces or deletes.
  The first settled write of a stored pull request makes its item, because the key fill passes over a pull request whose claims are settled.
  A repository that the head is read through holds every recorded commit too.
  Removed unread words keep the item unread until a complete authenticated read of its present words.
  The title of a merged pull request without a stored head hides it from who may not see the issue that it names, and shows it to nobody while its words are unread.
  A pull request whose words were all read once keeps its last decision after a push or an edit until the new words are read, and its item names the commit that is owed (`own_words_owed_head`).
  `first_unread_at` is the time of the write that left an item with something to read, also where its mark is settled later, and it is empty once all is read.
  Where the key fill makes the item, it is the time of the stored head's last event.
  An item keeps the keys that its words name and no issue has (`unfound_issue_keys`), and the creation of an issue claims the pull requests that hold its key there.
  Only a creation has to look, because no statement changes an issue's key, project or number.
  A new link, and an issue that the head row itself names, claim it at once.
  A read that GitHub refuses and a commit list that GitHub cuts off make the words unread again; an outage does not.
  The passes read commits only where attribution does (`Reconcile.readsEveryWord`), because the Apps share one hourly budget, so a linked pull request that was never read whole stays unread.
  Retained claims add protection but never choose attribution.
  Failed reads defer only reconciliation, not protection, and fresh unread work runs before deferred retries.
  Target maintenance denies ordinary request reads and writes.
  The block walk of the key fill settles the claims of older pull requests before it fills the target keys that depend on them, and commits both with its recorded progress.

- Graph and reference answers require access to both endpoints and to the protection recorded with copied words.
  A visible current source does not override an older copy's protection, and only an absent graph projection may fall back to its canonical source.
  A request admits each candidate document through request-role SQL before asking the document service for its live text; all-row viewers and pinned-version reads skip that extra lookup.
  Author- and credential-specific graph visibility remains an additional check in the reference reader.
  Source prelocks return no content and preserve the request's role and viewer; later statements read protection after any lock wait.
  The markers of document work stay server-only inside an admitted document write, whose transaction reads and maintains them through narrow owner operations.
  A node answers its parent's identity only where the reader may see that parent.
  Pointer admission checks a visible constraint's canonical placement separately from its projected issue field, under a dedicated declared owner operation that returns only applicability.

- Stored issue inheritance and strategic-priority membership are maintained from complete source trees, independently of the writer's grants.
  Readers keep inherited numeric values and, outside the `/api/v2` issue list, membership through an inaccessible ancestor but disclose no inaccessible source identity.
  Historical numeric reads reconstruct the value at their cut, with present grants deciding which subject and source identities can be read.
  Parked-origin classification follows the reader's uninterrupted visible ancestry rather than the stored global inheritance flag.

- Delivery attribution, merge-bot markers and queue snapshots have one current storage contract and bidirectional database compatibility writes while an earlier build can serve.
  Compatibility retains queue entry order and staging member-prefix meaning; obsolete tables remain until the contraction release proves equality and that no deployed build needs them.
  Aggregate readers retain their existing caller restrictions and omit inaccessible pull request identities.
  Repository count residuals require a separately approved reader population.
  Both session-group tables are server-only; a declared owner read inspects complete membership and lists a group only when every member session is visible.
  Unset viewer settings admit no session group.
  Deploy reads and writes and delivery-settings reads retain their full-member admission.
  The delivery settings answer their configured names as they were typed, since a save sends back the whole form that was read; the time of the last GitHub event and the reconcile error are about no project that the server can name, so a caller who does not see every project gets neither.
  Delivery timeline, measures and pipeline subscriptions refuse restricted members and end when an admitted reader becomes restricted; other live subscriptions retain their own admission.
  Each change of access costs a live view at most one recompute, beside the one that it falls in: the hub reads its readers again before it takes another view, and answers a frame that a socket refused from the body that it has already made for the present access.
  A view whose reader sees what it saw is not made again, since the access of every open socket is read anew every five seconds while a project is private.
  A reader whose access cannot be read waits for its retry, and no other reader waits for it.
  A deploy post returns one neutral conflict before comparing stored deploys or reading GitHub where the caller cannot read the repository's records or one of the program's deploys, except for that program's configured recorder.
  A recorded deploy leaves its event on each project that uses the repository, whether or not its writer sees the project, and the writer's answer names none that it does not see.
  The program lock serializes the admission recheck with deploy writes.
  Comparing first would expose a hidden deploy's commit, time or generation.
  Operational settings, compatibility markers and pending changes deny direct request SQL; declared owner operations read settings, while owner-run triggers maintain pending changes and staging prefixes without granting callers a privileged writer.
  Session-group membership holds no protection keys and takes no part in session-key propagation.
  Earlier releases retain their group mutations against the server-owned storage.
  Settings and delivery answers project hidden references on caller-local values; raw job identities remain unchanged until matching and grouping finish.
  Title selection uses the projected display fields so a query cannot match a hidden reference.

- A stored row about a GitHub repository, such as a deploy, a run, a merge-queue record or a pull request, belongs to no project of its own.
  Its reader must see every project whose issues claim a pull request that the row is about.
  A pull request is claimed by each issue that links it and by each existing issue that its own words name, whichever issue attribution chose.
  Where no own word names an issue, or those words are not read yet, the reader must also be a full member to whom the repository is not closed.
  A repository is closed to a reader when a project that they cannot see names it and no project that they see holds it as its default repository, a source or an issue's repository.
  The closed repositories come from the live links, read as the owner once for each statement, so a changed link needs no rewrite of the rows.
  Each row stores its target projects and two flags of the rule; a null flag means that the row is not filled, and full members alone read it.
  A viewer given as SQL expressions brings its own two repository lists, and the renderer refuses one without them: the functions that read the transaction's settings answer an empty list there, which would admit a hidden row.

- Whether a check's pass stands is judged on deploys, CI and pull requests that its reader may not read, because a member could otherwise not close an issue of their own.
  The owner reads those facts only in a repository that is open to the reader: for a full member one that is not closed to them, for a limited member one that a project they see holds.
  No field of a row that the reader may not read leaves the judgement, and any other repository counts only the rows that they may read.

- Deferred write-batch statements retain the execution role of the declared operation that queued them, and restore the request role before later request statements.
  Independent repeatable-read transport snapshots must resolve authoritative grants within that snapshot, restore the request role and replace all five transaction-local viewer settings before protected reads.
  No write-only listed-project hold may widen those reads.
  A visibility check of the live transports, the delivery recipients or the keyed answers that finds no viewer in its context answers an error.
  A check that let everything through instead would show what it is there to hide, and nobody would notice.
  The system-work mark is no viewer: live subscriptions run under it, so the server's own read names `model.ServerViewer`.
  A count of references applies the tests of both ends that the list of edges applies, also to a block whose item stays visible.
  No request can find what it may not see by taking away the rows of a table whose row security already hides them, so each read tests that a node is visible, not that no hidden node is there.

- For a role under row security PostgreSQL leaves the key out of the detail of a unique violation and shows no statistics in `pg_stats`.
  So a write that has to name a taken key reads it in its own statement, and the server reads statistics as the tables' owner.

- A keyed refusal is stored with each item that it quotes, and a repeat gets it only while its caller can read all of them.
  So a handler that quotes a row outside its path notes that row (`noteRefusalItem`, `internal/dispatch/api/refusal_items.go`).
  The committed empty answer of a document's removal can be replayed after its row is gone, to the same caller, key, method and path alone, under the answer's stored protection and the caller's present access; the replay claims no key and runs no write.
  A keyed write of a person's own agent mark keeps the messages its unread count read, and its replay answers only while each of them stays readable under the protection captured with it.

- Row protection relies on a project's key never changing and a project never being deleted, because a credential naming a nonexistent project places an otherwise unplaced row outside any project; any future project rename or deletion must settle writes carrying the old project name.
  An agent's conversation and a run of the command bar count a project's name only while the project exists, so a deletion would also open what the deleted project had closed.

- Every answer of the API takes its reader from `viewerFrom` (`internal/dispatch/api/sight.go`): the request's resolved viewer, or `model.ServerViewer`, which work that the server does for itself puts in its context where it starts.
- The reader of every answer of the API is the request's resolved viewer, or `model.ServerViewer`, which work that the server does for itself puts in its context where it starts.
  `requestViewer` (`internal/dispatch/api/graph_reader.go`) resolves the viewer and fails where the context carries none.
  `viewerFrom` (`sight.go`) cannot fail, and in a write it includes the hold on the project that the write's credential lists.
  While some project is private, a live view is read for callers that resolve alike (`access.CallerKey`), and an answer about Legion's state goes only to a subscriber whose viewer, checked after the read, is the one it was read for.
  Timeline, measures and pipeline views that people share are checked after the read too, and a difference found there is taken as the notice of an access change that did not come.
  That check sends no statement while the process holds its answer that nothing is restricted; without it, as once one member is limited, each recompute reads what the person of each open page sees.
  `store.WithSystemWork` only chooses the pool and names no reader, since a run of the command bar carries it too.
  `viewerFrom` answers a context with no resolved reader as one who sees nothing, and the server logs which function asked; the run of the API package's tests fails where one did.
  A write refuses a hidden target where it refuses a missing one, and in the same order for every reader, so neither the text nor the order of a refusal tells that something is hidden.

- An answering search transaction resolves its current viewer and every row-derived ranking input together, so a gate read or losing hedge cannot lend another snapshot's hidden issue order to its answer.
  Historical candidate bounds apply the item's owner rule before limiting rows; a stored keyword version's project label does not establish ownership of a conversation file.

- The store decides at each boot how keyword search ranks, from the database alone: BM25 where the database holds the extension `pg_textsearch`, PostgreSQL's built-in text search where it does not.
  No setting chooses, since a setting could contradict the database.
  It reads whether the server loads the library from `pg_textsearch.library_version`, because a login with no special rights cannot read `shared_preload_libraries`, and an unloaded server still accepts the extension's other settings.
  A run of migrations decides under the migration lock.
  A server that leaves its migrations to `envoy-dispatch migrate` decides again at its boot without that lock, which the next release's run can hold for a whole index build; that boot is the only one that sees a library gained or lost between two releases.
  The store creates the extension itself, since a recorded migration never runs again, and leaves the statement out of the landed files in memory, so the files keep their checksums.
  In the same way it lets a login that may not update the extension `vector` pass the one migration that updates it, since every query runs on the older version.
  A database that holds the extension on a server that lost its library is refused before any migration: every read and write of a table with a `bm25` index fails there.
  A boot that takes the built-in ranking records it in `search_builtin_ranking`, and only that record starts a move, in which a process answers from the built-in read until every search index is built.
  Without the record, a database that has always ranked with BM25 would leave it for a whole index build whenever one index was missing.
  Both rankings read one table, `search_items`, and differ in one statement, so a move copies no data; what follows the candidate read does not know which ranking ran.

- `issue_last_event`, each issue's newest event id, is written by the statement triggers on `events`, the event append's upsert and the release pass `issue-last-event-fill` alone (`internal/dispatch/store/README.md`); `changed_after=` reads it, and no column of `issues` carries it, so the append's update of `issues` stays heap-only.
  The triggers' functions run as the tables' owner, since a writer may not see an issue's newest event and an id kept as the writer would be too low.
  The upsert is part of the append's statement and so runs in that statement's role: `lockEventOwner` refuses a request's append on an issue its writer may not see, and an event the server derives there is appended whole as the owner, under the rule that names it (`OwnerDerivesIssueEvents`, `OwnerRepairsIssueTree`).
  `issue_folds`, each issue's key and title folded as the Board's `q=` matches them, and `issues_never_appended`, the issues at `last_seq` 0, are written by `ENABLE ALWAYS` row triggers on `issues` alone, in the writing transaction, and each is filled by its migration in one transaction with its triggers; the append, which writes `last_seq` from one value above 0 to another, runs neither trigger's function.
  Their functions run as the owner too, so that no policy withholds from the writer a row that these tables have to keep.

- An issue's key is its project's key, a hyphen and its number: the create path makes it at the insert from the project's key and its `next_number`, and no server write changes an existing issue's `key` or `project_key`; a project's key holds no hyphen (`contracts.ProjectKeyPattern`).
  The trigger `issues_key_has_project_prefix` guards it in the database: an update of either column of `issues` that leaves a key outside its project's key fails with `check_violation`, whatever the statement's form.
  The `issuecolumns` analyzer (`internal/lint/issuecolumns`) refuses a non-test write it reads that sets either column, in SQL or through the PATCH's column builder (`set`).
  The `/api/v2` list's `roots=`, its cut of inherited `advances` (`v2_cut_roots`) and the index `issues_cross_parents` read a parent's project from its key and read no parent row, so each rests on that invariant.

- The `/api/v2` issue list holds its reader's access rule: no row names or counts an issue its reader may not read, and a walk up or down a chain stops at the first such issue.
  A row's inherited priority is the exception: `resolved_priority` and `priority=` read its whole parent chain for every reader, as the issue read does, and `priority_from` is null where the reader may not read the project of the issue it names.
  `/api/v1` keeps an `advances` entry that comes from an issue its reader may not read.
  A reader who does not see every row gets list texts of their own, which take those values from above a hidden parent through `dispatch_issue_inherited_values()`; every other reader gets the texts that read `issues` alone.

- A table derived from other rows is kept in one of two ways.
  Row or statement triggers on the rows it derives from write it in the writing transaction.
  Otherwise it is kept from a change source that already carries each change - an owed table its writers' triggers fill in their own transactions, a NOTIFY, a cursor - by a loop that source wakes, which also runs a pass at boot and after each LISTEN of the process's listener hub, since Postgres replays no notification sent while nothing listened.
  Each such loop's wake is registered on that hub in `cmd/dispatch`'s `configureWakes`, before the hub runs, and passed to the loop, so the wiring of every loop is in one place and a test hands a loop wakes of its own.
  A timer stays only to check liveness at constant cost, never to rescan or rebuild what a change source can name.

- A check's `ci_check` names an individual CI job, not a merge gate such as `merge-bot` or `merge-window` (`INVALID_CI_CHECK`).
  Dispatch accepts an agent result only at the repository and commit where it verified that the job had no runs or only skipped runs.
  The whole-suite job named `ci` provides repository CI evidence, not evidence for an individual check; a map entry cannot give it authority over that check.
  A counted run takes precedence at that repository and commit, even if it arrives after the agent's result.
  Expiry of the listener record does not restore a superseded result.
  A ci-ok run that started at or after 2026-12-19T02:00:00Z proves no check, since ci-ok is a roll-up of every job and a check names the job or target that proves it, and the ci-ok runs from before then still decide a check whatever later ci-ok runs its head holds (`CIOKEvidenceEnd`, `internal/contracts/ci_ok.go`):
  the one selection of a check's runs holds the rule for the results read, the check states settler and the merge gate alike (`internal/dispatch/cichecks`).
  A document write that introduces a `ci_check` naming ci-ok is refused, and settlement deletes one a browser introduces;
  a check the document held with it in its newest version from before 2026-12-19T02:00:00Z keeps it.
  Dispatch records GitHub's commit statuses;
  the listener records the statuses its App's webhook delivers, the terminal ones, onto the records it holds of their commit, since a status names no pull request, and with `ENVOY_GITHUB_CI_COPIES=on` it publishes those statuses' copies.
  A commit status and a check run of the same name stay separate entries, so one cannot retire the other.

- A results read discovers whole-read requests before persisting them in one conditional batch.
  Close preflight uses that discovery without flushing on the pool; it persists a nonempty batch in a short transaction outside the close action's commit hooks, so a refused close stores the refresh without committing its Idempotency-Key.
  Dry-run, read-only and at-cut reads add no refresh writes.

- Dispatch's CI intake writes a Postgres CI record from the listener's copies of GitHub's CI deliveries on `ENVOY_CI_COPIES`, its receipt of each copy on `ENVOY_CI_RECEIPTS` and the repair's answers on the GitHub lane, through the durables `dispatch-ci`, `dispatch-ci-receipts` and `dispatch-ci-notifications`.
  The intake binds the `dispatch-ci` and `dispatch-ci-receipts` the topology declares and creates `dispatch-ci-notifications` itself;
  it deletes and changes none of them, because deleting a consumer of an interest-retention stream can remove its unread messages.
  Only the intake writes the CI record: the repair (`internal/dispatch/cievents/repair.go`, run by the delivery reconcile's pass) reads from GitHub the one object a later event proves owed and publishes GitHub's answer on the lane for the intake to apply, so a repair and a delivery of one object are ordered by the record's one rule, never by which arrives first.
  A completed job failure can reach the daemon before the suite settles, including a whole-suite job a check's map names.
  `check.state_changed` carries that failure as evidence without making it the check's verdict.
  A plan, step or role-holder change can change whether an absent-job result counts.
  Its write marks the issue that owns the check for publication and the merge window in the same transaction.

- Which `before_merge` checks of an issue apply to a pull request is one function, `internal/dispatch/checkapply`'s `ChecksForPR`, which the results read, the check states settler and the merge bot's gate call.
  A check that names branches applies to the pull requests on them, and one that names none to the pull requests on branches no check names.

- Dispatch delivers and retries a comment's mentions, role mentions included, so a sender adds no liveness check or relay.
  A delivery is judged by the receiving registration's authenticated credential, not by a session's authors or its earlier project use.
  The outbox and listener read the stored item's canonical protection again at their final send boundaries; an unread verdict keeps the durable delivery pending.
  A frame waits for its connection before that verdict and never after it, since a wait for the next connection has no bound: a frame that the connection fails is judged again.
  The application gives the outbox its access checks as callbacks, so the outbox imports no project policy.
  Dispatch's own refusal, to the credential that still holds the registration, ends an event on a topic that the session follows: the listener acknowledges it and counts it as `recipient_refused`.
  A refused item on the session's own subject, and a copy that waits for a role, is given back, because the access or the holder can change before it expires.
  The verdict on an item that a cluster listener asks about carries the event's payload and summary as its receiver may read them where Dispatch's one event projection changes them, and the listener writes them into that session's frame alone.
  That verdict also says where the envelope's `in_reply_to` leaves that frame, which is where the projected payload does not name the item that it answers.
  The rest of the envelope follows the projected content: the listener asks no second question about a session that a field names.
  An edge listener gets a verdict and no content, because its server stands at a public address and Dispatch cannot check the credential that a question names.
  It asks on a subject of its own and reads the answer at an address of its own; its NATS grant alone holds both, and Dispatch knows from the subject that an edge asks, never from what the request says.
  It asks about the event as its own projection leaves it, without the followers, writers and references that the session may not see.
  Where Dispatch's projection would still change that event the verdict is no, and the edge listener ends the event, counts it as `recipient_part_hidden` and logs its id and type.
  The reference to an earlier message is the one exception: the verdict says that it has to go, and the edge listener takes it out with the words that it quotes (`contracts.WithoutReplyParent`), so that a person's reply arrives.
  A projection that fails, or that has no receiver to project for, is an unread verdict.
  Dispatch's announcement of the build it serves has no stored item to judge and names no project, so it passes without a verdict.
  A role's kept copy stays private until a current eligible holder can take it.
  A hand-over of an item to a stopped agent's Legion daemon is a delivery as well, because the daemon answers from that agent's conversation: Dispatch judges it for the project of the agent's registry entry, and judges whether the writer of a post may see that agent.

- Dispatch judges a post's stored writer before it asks the listener: a session, or the project of a role's name, that the writer may not see is answered as one that does not exist.
  A message to a session that nobody knows waits on that session's subject, except from a limited member, who does not see such a session.
  For a session that the writer may not see, Dispatch publishes an envelope without the text on `bus.UnseenSessionSubject`, which no consumer reads, so both messages read as queued and a second try gets the stream's own duplicate answer.
  An answer keeps each session that its text names as typed.
  The outbox judges at each try whether the answer's writer may see a session that nothing but the text names, and an unread verdict keeps the copy pending.
  A role that nothing but the text names is judged by its holder in the same way, there and at the listener, and counts as vacant where the writer may not see that session.
  Only a session that a write names or adds as a follower can refuse the write; one that merely receives its event is judged when its copy is sent.

- A control reply of an agent checks that the caller may see the named session before it judges the requested turn, and checks the recipient's access again after the producer answers.
  An admitted stop records its withdrawals before that last check, even if the caller disconnects or loses access.

- Every listener reads Dispatch's stored privacy answer from the stream leader every two seconds, including edge and static-user listeners.
  A fresh `open` answer, or a never-stored answer, preserves delivery without a running Dispatch; `restricted` requires an item verdict, and unknown answers hold Dispatch items for retry.
  A never-stored answer says nothing of the list of private projects, which then holds as it stands.
  A transient hub failure keeps the last valid answer until 30 seconds after its read started, on either the monotonic or wall clock; a reconnection neither ends nor extends it.
  A refused read, an invalid or server-written record, and a missing answer after a stored one was seen make the answer unknown at once.
  Only Dispatch writes the answer, in its own provisioned bucket, which an older private-projects writer cannot erase.
  Every restricting write takes one transaction lock before other locks and stores `restricted` anew, and the first one waits 35 seconds before it changes the database.
  Later code that starts closing a project uses that same guard.
  An enabled restricting route must outlive the caller's request, the 30-second shutdown grace and the API's five-second transaction bound; none may end its write before the guard finishes.
  The reconcilers of several processes share that lock with each other and never with a restricting write.
  A reconciler opens the answer only under that lock, after reading its revision and the database on the lock's own connection in a new snapshot, and only over the unchanged revision.
  The reconciler never waits for the lock at startup or during a periodic check.
  Use reports and item checks retain separate bounded service capacity.

- An item that waits only because nobody can say whether its receiver may have it does not run out.
  The listener moves it into the hub's store of waiting items before its limit, and gives it back once it can be judged (`docs/architecture.md`, "Dispatch receiving credentials").
  The listener does this, and not Dispatch, because it alone sees each such item, whoever sent it, and knows why it waits.
  It uses a store, and does not renew the item in place, because a renewal needs the memory of one listener and leaves operators no place to watch.
  A refusal, and an error that Dispatch answers about one item, are answers: such an item ends as it would otherwise, since the store must not keep what may never be delivered.
  An item leaves its old place only once the store is known to hold it, and the store only once the stream is, so a failure in between can show it twice and never loses it.
  Dispatch's relay counts no time of such a wait toward an intent's 24 hours.
  Where no post can be judged, the later posts to that addressee wait with the first one, in their order; where one post alone is undecided, they pass it, because they can be judged.
  A judge answers a refusal before it answers that an item is undecided (`envoybus.ErrItemUndecided`): a wait would show the writer the session that the refusal hides.

- Undelivered-role notes and their summary messages retain every source's projects, required parties and author-only readers, so a visible destination issue cannot disclose protected counts or references.
  Where the sources of a summary stay unknown for ten minutes, only a reader who sees every project reads it, its message events and the replies that quote it.
  Retries attach only verified source identities and retain protection already copied.
  An unresolved summary remains an unfilled row; bounded late-marker repair acts per message and does not prevent unrelated ordinary messages or events from being read.

- Dispatch sends each `controller.feed` copy only to the project's controller role.
  It publishes no copy on an owner topic, issue route or follower's subject.
  A feed waits in Dispatch's outbox for a live holder, without taking a copy on the role's expiring kept lane.
  Each project's feeds use an outbox owner key apart from its ordinary events, so a vacancy cannot hold up those events.
  A new claim wakes that project's pending feeds; the outbox's ordinary retries still run if the claim wake is missed.
  An unread takeover copy that the listener reports expired waits in Dispatch under its takeover key, not a second expiring keep.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until someone hands it to another person.

- A Dispatch process whose roles include `worker` runs the push sender, under one renewable hold, woken by event commits and a timer.
  It records waiting asks and their deliveries together, then checks the Inbox rule again before sending to a device.
  To own a device, or to be chosen as a recipient, gives no access to an ask: the sender's `WaitingPairs` and `AskWaitsOn` callbacks apply the present Inbox and source rules.
  The final send refreshes the recipient's whole waiting projection before building its badge and waiting IDs, so revoking one ask cannot disclose it through another ask's notification.
  It also checks the device's present owner and browser-session generation.
  Waiting records inherit their ask's protection; devices and delivery queues remain server-only transport records.
  First-device enrollment records the asks already waiting on that person without sending them.
  Enrollment and the sender's comparison take the same transaction lock, so asks that begin waiting after enrollment are not mistaken for that baseline.
  The notification's data carries the waiting list and its read timestamp, so the worker can use them whether a browser delivers raw push data or a proposed notification.
  A delayed push never closes or replaces a newer notification.
  The worker silently re-shows the newer one when the tags match.

- A live socket holds the credential that admitted it, and access notices retire its viewer before the next relayed batch.
  One process-wide five-second epoch also retires viewers when a notice is lost.
  An event stream over HTTP reads each pass with its reader's present access, taken anew at each pass or once for each epoch; what a pass read under an epoch that has ended is not sent.
  Bounded rechecks end a socket rather than keep an unreadable viewer, except while nothing is restricted: then the socket keeps the viewer it has and reads again.
  The event log's shared identity and cursor reads cover the whole log, while scoped rows are read under the receiving request viewer before they leave.
  The shared event-log page and replay reads include the privacy-required condition in the same snapshot, retire the process-wide epoch on the first transition to restricted before publishing, and re-resolve each socket's viewer per page while any restriction stands.
  A document socket checks the protected document row before incoming appends and outgoing bytes, using the admission credential rather than the append's author.
  A scoped document reader checks changed content as well as access changes, since its newest writer can change the row's protection without an access-list notice.
  Sockets that can read every row share the public path without another per-batch database read.
  An event page that is read for a viewer with hidden rows is never kept, and its tag is taken of the projected bytes, since a session or an item can become hidden with no new event.
  The event of a person's own agent mark reaches them whether its session is visible, hidden or missing, so its absence never says that a session exists.
  Row security gives that event by login and knows no scopes, so each statement that reads the log for a recipient applies `ownMarksInSight` before its limit: a credential without the person scope gets the mark only on a session that it may see.
  That event is appended as the tables' owner under a declared rule, because its writer may not see the session.

- The live delivery view keeps raw settings, populations, job names and the generation's freshness verdict apart from the answers that a viewer reads.
  Jobs are matched and grouped by the raw values, and a viewer's own selection uses the projected text that they are shown.
  Encoded answers and expiry results belong to the cache keyed by viewer; a freshness frame is projected where it is written.
  The frame writer refuses an access epoch that has ended, and the path of an all-public deployment adds no read for projection.
  Readers who see every row share a view, and any other view belongs to one credential, since two credentials of one person can see the same now and differ after the next grant.
  Each view is read with the present access of one of its readers, and a body that was read with other access than the view's key goes to nobody.
  Unless a notice of that change has come, the hub then ends the present access as one would, so it reads each page again, and gives it another view or has this one read again.
  While nothing is restricted nobody can see less than another, so the hub reads a shared view with the access that it holds and sends no statement for it.
  Each change of access costs a view at most one recompute, beside the one that it falls in: the hub reads its readers again before it takes another view, and answers a frame that a socket refused from the body that it has already made for the present access.
  A refresh of access at which nothing changed costs no recompute: the hub keeps with each body the inputs that it was made from, read in the snapshot of its rows, and one read for every view must find them the same before a body serves the present access.
  So an input whose change a view can miss belongs in that read (`deliveryInputsSQL`), as it stands before anything is left out.
  The protection of a pull request, a run and a deploy is such an input, because a new pull request at a run's commit changes it and logs nothing.
  The row policies leave a hidden pull request out of the body's own reads, so this read selects the pull requests of the view's window itself.
  Nothing logs the project of a session or the issue of a check run's pull request, and the log gives an old pull request that still counts as unfetchable a time outside the view's window.
  The protection keys of a pull request log nothing either, and neither does a repository that closes to a reader or opens to them.
  That read looks past row security, so a body made again that says the same keeps its bytes: no frame and no time in it tells a reader of a change that is hidden from them.
  A reader whose access cannot be read waits for its retry, and no other reader waits for it.

- Where `DISPATCH_CLICKHOUSE_URL` is set, each Dispatch process whose roles include `worker` applies Legion's event store schema to that ClickHouse at boot (`internal/dispatch/telemetry`, whose `REFERENCE.md` lists each table), in the background and under a Postgres advisory key of its own, so a ClickHouse that is down holds neither the boot nor the Postgres migrations.
  Only `worker` needs the schema login and writes migration versions and each project's visibility, which the public views use to hide private projects' rows.
  An `api` process reads the store's views with the URL and read login alone, without a schema login.
  Every other row is the reader's: Redpanda Connect, on the configuration the schema ships, reads the owners' subjects of the bus through a JetStream durable for each stream, and the typed tables keep one row for each event under its owner's id, because the bus delivers at least once.
  The schema is the repository's, forward only, applied once per version, and records each version in `events.legion_schema_versions`.

### The NATS account layout

- `natslayout` declares each step of the hub's move out of NATS's global account: the step's accounts, where each identity sits, the imports and exports between them, and the server tag that names the step.
  It is the one source of the layout: Cipher's callout places a client by the step its server's tags name, `infra/core` renders a step's accounts from it, and the writer hold's command reads the same declaration.
  Its one NATS configuration scanner, `PrepareConf`, which the broker also links through `internal/cipher/config`, accepts only the forms the renders and the bundled chart write and refuses everything else, and resolves in memory only the includes and variables its caller allows, so nats-server's parser reads no file and no environment variable.
  `staticcensus` reads a rendered `auth.conf` through it with nothing allowed.
  The declared-graph digest reads rendered configuration through it with nothing allowed, and excludes only the declaration's closed per-stack crossing kinds.
  `infra/core`'s closed-limit check reads generated hub configuration through it with the chart's `auth.conf` include and its three route and server-name variables allowed.

- `natslayout/reviewed` holds the reviewed data that judges a declaration: the placements, the family table and its classification, the closed lists and the fixture writer grants.
  It is written apart from the code it judges and imports nothing of `natslayout`, so a change to that code cannot move the expectation with it.

- `natslayout/verify` derives each refusal of a declaration, naming its rule, from the declaration, its occupants' grants and its streams' captures.
  It decides nothing at run time: `infra/core` runs it before it writes a step, and the layout's tests run it on the declaration.
  At the containment step it judges `reviewed`'s cut writer sets, the grants each cut leaves its writers, not the rendered listener grants, which hold more.

- `natscensus` reads what every declared server holds, its connections and its accounts' graphs, through the system account, for the writer hold's census, and judges none of it.

- The hub's authorization assembly in `infra/gcp` owns the refusal of a static user whose rules admit a protected subject, a stream barrier or a flow-control form; `core`'s generic validation of an authorization, which `aws:NatsService` also takes, refuses no such user, and the ECS NATS service renders only the rules its deployment writes.

### The infrastructure module

- `infra/` is the Go module `github.com/sjawhar/envoy/infra`, released on its own: the Pulumi plugin whose components deploy Envoy, and the `envoy-infra` command.

- Its import path lies under this module's, so it may import `internal/` packages such as `internal/bus`, but it builds apart.

- The provider's census gate starts no external work during preview and checks a fresh reading on every update.
  Its live mode and the census command share one UID-fenced Job starter, while its output mode binds a reading to the consuming run, attempt and commit.
  Both modes use the same connection and guarded-window evaluator.

- The census reads writer holds through the broker, not its database.
  The broker admits a listed Google hold reader only on the literal hold-row GET and answers a verified row with the database clock from its transaction.
  Every census hold read requests verified-snapshot mode through `natsholdwire.SnapshotHeader` (`X-Envoy-Hold-Snapshot: 1`) and requires the matching acknowledgment before accepting a `200` row or `404 no_row`.
  Marked reads verify signatures and the shared floor for every admitted role: a listed reader, Google operator or Kubernetes operator.
  A census read against an older broker fails closed as `hold_unreadable`.
  The hold row is the census's only evidence of a pause: it reads no ConfigMap and no pod of the hub, and no hold excuses a server that the hub's StatefulSet declares from answering.
  `natsholdwire` defines those additive read and no-row responses and snapshot header constants without importing broker or infrastructure code, and effective phase metadata never replaces the stored signed fields.

- Each package `infra/core` imports becomes a release input of the plugin, so `core` copies small listener rules rather than import them.

- `core` imports `natslayout` and its verifier, since a layout ships at the envoy-infra pin that applies it.
  The verifier brings `nats-server/v2/server` (`SubjectMatchesFilter`, `NewSubjectTransformStrict` and `IsValidPublishSubject`) into the plugin and `envoy-infra` alone.

- `core` also imports nats-server's `conf` to parse the one input of the deny digest, a hub's `auth.conf`.
  The digest holds each static user's name and nonempty deny set alone, the held marker riding its own pod-template annotation and the step the callout annotation, so a step or the held marker alone leaves it unchanged.
  Custom static grants stay supported: a user passes with denies that cover what its allow admits.
  The proof of effective flow-control protection after an apply is the writer hold's, never the pre-apply reads' or their digest's.

- `infra/aws-provider/` builds a corrected Pulumi AWS plugin from pinned upstream sources.
  `.github/workflows/release-envoy-infra.yaml` publishes its platform archives and corresponding source under a release tag of their own, with checksums and provenance.
  The consumer's explicit AWS provider selects that plugin's version and download URL; the component only inherits the provider and refuses any other version.

- The bootstrap of `aws:Dispatch` runs as the server's master login, and inside a database that Dispatch's login owns.
  It resolves names in `pg_catalog` alone and names the schema `public` for each extension, because a function that another login made in `public` would otherwise run as the master.
  It runs before the service, the backup and the restore change, so a failed upgrade that left the server below PostgreSQL 17 stops the update while each task still fits that server.

- `infra/eventstore` renders Legion's event store with no cloud's types: the ClickHouse server's files, its logins, the Keeper ensemble's file of a store of several replicas, the backup job's script and login, and the bus reader's configuration and environment.
  Each cloud's component turns them into that cloud's resources, so every cloud's store runs the same files, and the reader runs the configuration Legion's store tests run (`internal/dispatch/telemetry`).

- `gcp:Dispatch` renders one Deployment for each entry of its `roles` input from a copy of the server's role and pool table, which a test holds equal to the server's; the entry that runs `api` is the one the app Service selects, and its Deployment waits for every other entry's.
  With `roles` and `migrateStep`, every Deployment of the component waits for the migrate Job, so a migration that fails changes none of them.
  It refuses an entry that runs `api` without `rooms` or `rooms` without `api`, because no Service routes the document socket apart from the API, and a document room's state does not yet survive the loss of its process.

## Invariants

- Broker test IO give-up is admitted against the process's actual declared development backend and test-enabled build, never a guessed remote store.
  A diagnostic opens no store and, with give-up unset, requires no backend declaration even inside a pod.
  The admitted process clock replaces the judge's HTTP, sender, startup and access-read bounds without changing token, proof, grant or hold lifetimes.
  The judge stores that clock once at construction so its clients, startup aggregate and access reads cannot receive independently supplied clocks.
  Sender clock injection remains internal to preserve the public client's configuration contract.
  Nil clocks preserve product IO bounds; the shared reader's armed bounds also affect judge runs and assignee reads, while earlier parents still win.
  Armed callers can also end their own wait for another trade or token invalidation; one caller's cancellation never ends the trade another caller owns.
  An inactive-token refusal still invalidates the matching cached token when that wait is canceled, without clearing a replacement.

- The Envoy image (`docker/Dockerfile`) also builds `envoy-infra`, so a Kubernetes Job runs `envoy-infra buckets create` from the image a deployment already pins.
  Its build stage holds no copy of the root `go.work`, so it makes a workspace of this module and the Envoy module in `infra` alone, and the image's other binaries build from `packages/envoy/go.mod`.

- A session reads every message through its own durable consumer on `ENVOY_NOTIFICATIONS`, which keeps its place while it is away and acks only what it took: add no plain NATS subscription and no fallback.
  Delivery is at least once, and topics are not ordered against each other.
  The notification stream keeps ordinary notifications and any session CI references and receipts for up to 72 hours, including while a session consumer is absent.
  With interest retention enabled, the session listener's retention durable keeps these messages to that age.
  `ENVOY_CI_COPIES` stores full GitHub continuous integration bodies and oversize markers for up to 12 hours.
  `ENVOY_CI_RECEIPTS` stores a body-free receipt for Dispatch for up to 72 hours.
  Only deliveries matching a durably registered `ci` follower also produce a reference and receipt on the notification stream.
  The session listener resolves the reference without changing the session's resume position or opening a second consumer.

- The notification stream's four end readers (`NextStoredMessage`, `FirstStoredMessageSince`, `LastStoredMessage` and `LastStoredSequence`) answer `nats.ErrMsgNotFound` or zero only when the leader lists no message the read requested, and a listed message they cannot read twice is `bus.ErrUnreadableSubject`, which callers in the listener, Dispatch's outbox and the session reaper treat as an unfinished read.
  `StoredSubjects`, which lists the subjects a lane holds, follows the same rule: an answer that is not the leader's, or that lists fewer subjects than it counts, is an error, so a subject missing from its list held nothing at or below the stream sequence that the answer names.
  A shared read filter must not erase a role or session the caller already knows: the caller carries that identity to the single persistent-miss ERROR and count boundary.
  Identity belongs in the ERROR, never in metric labels; listener writer values remain bounded to `listener_session` and `listener_role`, and caller identity cannot change another service's configured writer.

- A task subagent has an exact private agent subject on its parent's consumer, not a separate login.
  For a direct send, the listener checks the parent's credential and the child's exact registered subject.
  A child subject confers no subscription to siblings or to a parent that did not register it.

- A per-session form, the subject a publisher stores a copy for one session on (Dispatch's `notifications.dispatch.agent.<project>.<sid>`, the merge-state copy, the broker's wake `notifications.envoy.brokerwake.<sid>` and the listener's notice `notifications.envoy.notice.<project>.<sid>`), reaches only the session it names, as that session's own subject: its consumer filters on it with no follow, the durable path routes it by its subject, and a successor's hand-over carries it.
  A follow that covers another session's form keeps every other event it covers, and the relay withholds the copy, judged by the stored subject.
  The relay writes two headers of its own on each frame, never a stored message's: `Envoy-Subject`, the session's agent subject for a copy on its own form, since every deployed client takes a frame as its own only there, and `Envoy-Scope-Subject`, the subject the copy's projects are read from where that is not the shown subject: the form, or a trusted origin that is a form, an agent subject, or a role subject or kept role lane that names a project.
  An edge socket ends a frame whose scope subject it cannot read, and the message is lost, so a release that writes a new kind of scope subject follows one that reads it.
  Dispatch's form preserves a direct Send's first-handling proof for its named session, with the same enrollment checks and separate authenticated origin record as the legacy subject; the other forms do not qualify as a direct Send.
  The private rule, the edge rule and the edge socket judge one scope of a copy that one function derives (`copyScopeOf`, `cmd/listener/copy_scope.go`): its session from the subject it is stored and shown under, its projects and repository from the subject it was first read on.
  An edge socket takes the scope subject only in the one form the relay writes, judges the copy's scope from it with that function, and strips every case of the header before its host.

- Each forward and keep the listener stores names, in `Envoy-Origin-Subject` (`native.HeaderOriginSubject`), the subject its message was first published on, one value the listener sets and never takes from a route's caller, since that subject alone may name the project the message belongs to.
  The listener reads that header back only on the three-token agent subject and its own kept, resume and takeover lanes, and takes the stored subject everywhere else, so a publisher's own header proves nothing (`bus.KeepOf`).
  An edge listener's NATS user can publish on those subjects too (`natsgrant`), and so can Dispatch, whose grant builds on the listener's `notifications.>` (`natsgrant.Dispatch`) and which stores a person's message on the three-token agent subject, so the header proves where a message was first published only against publishers that are neither listeners nor Dispatch.
  The header alone stops no copy: where only it takes a copy past the server's max payload, the listener stores the copy without it, with a WARN line and a count.
  The one exception is a header that a reader could withhold the copy for and that nothing else in the copy stands in for (`bus.OriginNamesMore`): one that names a project or repository that the copy's own role and topic do not, as the private-project rule reads them, or one on the merge-state form, whose repository the edge rule reads from the payload.
  The bus decides that, and the private-project rule and the edge rule judge the copy by code of their own, so one test runs both rules over every subject family and refuses a header that the bus would drop and a reader needs.
  For such a header the listener stores no copy, tells the session the message names as its sender, and holds back no message behind it.
  In the same way the relay sends a frame without its scope subject where only that line makes it too large, but it keeps the line for such a header and for a copy stored on a per-session form, so the session gets the too-large notice instead.
  A missing header or line permits nothing: a reader judges such a copy by the subject it is stored on, so a Dispatch direct message of no project that is handed over without either reaches no successor that a project rule limits.
  No reader takes an origin that is malformed or holds a wildcard (`bus.ConcreteSubject`), so the publish route refuses such a role topic, the send route refuses a target that is no session id, and no path copies a role message that a client published by hand on such a subject, which nats-server allows for a literal `*` or `>`: the role lane, the durable path and the relay end it.

- A message stored on the broker's lane or the notice lane reaches a session only under its writer's id form (`native.LaneMessageIDAllowed`), read with JetStream's header syntax and judged by the subject it is stored under.
  Its raw header block must be one JetStream itself reads as written: canonical CRLF lines up to its first empty line and nothing after it, one `Nats-Msg-Id`, and no header a direct get adds.
  `ENVOY_NOTIFICATIONS` keeps each `Nats-Msg-Id` for its whole retention, so the stream applies each key once and a replay aimed at a lane stores nothing.
  The id form checks shape, not the writer, since a listener's or a host's NATS user may still publish on the lanes until their grants close them.

- A role's holder is a session, and its claim names the holding process: a relaunch takes the role back once the old process stops renewing it.
  A role message goes only to the holder, never to the role topic's followers, and the holder's own echo is dropped.
  Each claim carries a holder epoch that only a change of holder raises and that never goes down or repeats for its role; Envoy carries it so that Dispatch and the daemon can check a former holder's effects against it, and each listed Envoy route refuses an older stated epoch as `superseded`.
  An answer carries a claim's epoch only where it names that claim's holder, so an edge listener tells no epoch of a holder it hides.

- A session's state comes from its last registration alone.
  An `unresponsive` session keeps its claims, and messages wait for it.

- A session's interest row is deleted only once the session is gone, save a row this build cannot decode, which a removal of every topic deletes: a removal that empties a row stores it with no topics.
  Every registration stores the session's own agent subject, so a row with no topics is a session that follows nothing, which every reader that decides delivery takes as no row: it names no listener that owns the session's direct messages.
  So a row missing while the session is not gone is one the bucket lost, or one this build could not decode, and a rebuild of the session consumer's filter holds on it: the filter stays and no pull starts until the row is stored again or the session is gone.
  The hold sends the session's next registration to the full path, which stores the row: the unchanged path decides from the listener's copy of the bucket, and a copy that missed the loss would keep the row unstored and the hold open.

- A handover gives a replaced session's mail only to a session whose known-session record names the same principal as the replaced session's.
  A replaced session with no record gives no access: its handover waits with nothing copied, and the successor is told, until a record shows that link or the handover's life ends.

- The listener's copy of the role claims serves lists; every act on a role reads the claim from the bucket, since the copy can lag it.

- A frame can carry a session id with nothing that says whose session it is, so while a project or a person is restricted, and always at an edge, the relay leaves that id only to the session it names.

- The topology provisioner owns `envoy_private_projects`; Dispatch alone writes one key per private project and the completion marker `synced`.
  Every listener but an edge listener holds each broker token to the private projects it names from a synced listing.
  Before its first synced listing, a listener treats a missing or unsynced bucket as absent and reads no project as private, because there is no complete list to enforce.
  A refused read is unknown even before that listing, and a missing, unsynced or refused bucket after it is unknown until another synced listing.
  Other failed reads keep the last list for 30 seconds, after which the listener refuses acts for projects the token does not name.
  A failed read after an absent reading, a missing or unsynced bucket before the first synced listing, leaves no list at once.
  The relay holds a session by its registration entry in the session registry, which every replica reads through its own watch-fed cache, never by what the replica that took the registration remembers, since one task relays every session consumer of a machine; a credential another replica writes takes effect on a replica once its cache receives it, and the registry is eventually consistent by design rather than fenced to the leader for each frame.
  An entry or a known-session record that records no scope, one an earlier build wrote or rewrote, is held as a private project's the token does not name while such a project exists, so a rolling deploy fails closed rather than open: each carries the time of the write that recorded its credential, which an earlier build's write leaves behind.
  A role claim records its credential only once it lands, on the entry and, for a broker token, on the known-session record, so a stopped session is judged by the token that last claimed with it; both writes land only while the entry carries the admission token and registration time of the claim's own refresh.
  A registration refused for a private project's topic while the leader confirms the session's interest row missing narrows the entry's projects to those its token names before it answers, so every relay withholds such a project while the hold keeps its topic in the consumer's filter, and an entry it leaves with none reads as one whose scope nothing recorded, never as a token of no project's, which every token is shown; the write lands only while the entry carries the admission token, broker-token mark and projects its first read found, so a registration admitted since, or a role claim's credential naming other projects recorded since, keeps its own token's projects.
  A clean stop judges its conditions on one live revision, copies that revision's credential and admission token onto the record only while the leader still holds that revision, whatever registration the record names, and deletes that same revision, fenced on it, so the record always holds the scope of the revision deleted and never an older revision's over a newer registration's; a claim whose record write comes after that delete lands only where the record names its registration's token, so a newer registration keeps its own credential.
  Two Dispatch processes whose roles include `worker` write the bucket at once with no lease; a write that deleted a key reads the private projects again, lists the bucket after that read, and puts each key of that read the bucket lacks, so a project private at a write's last read holds its key once that write and every write that deleted it before that read have ended.

- A role's holder generation lives in one Cloud Storage object outside NATS (`rolegeneration`), which a recovery raises before the role service serves again.
  Every update is a compare-and-set on the object's Cloud Storage generation, so a write lands only on the copy it was decided from.
  The package imports neither NATS nor Pulumi, so a recovery runs it, through `envoy-infra roles generation`, with neither the store nor the role service up.

- A lease keeps a singleton loop to one holder but does not stop a late write of a holder that lost it.
  A late write does harm in three of Dispatch's loops: the merge window reconcile, the check states settler and the Legion state intake.
  A holder of one of their leases or holds advances its generation (`duty_lease_generations`) before its first write, and every write of these loops, save a wake (`pg_notify`), the GitHub client's rate ledger and the intake's age-based read prune, goes through the fenced calls of `internal/dispatch/duty`, which check the generation in the write's own transaction.
  A write made through the pool alone lands after the lease is lost, and nothing reports it.
  The check compares generations, never how fresh the fact is, since a guard on freshness needs its own rule for each kind of write and misses some of them.

- A NATS subject Envoy sends has one exported name in its owning package, and `natsgrant` builds every grant from those names, so a client and its grant agree.

- Every grant built from `natsgrant` that the auth service issues or a hub renders denies each protected consumer call its allow reaches unless the owner list keeps that call.
  The inventory is built from the stack's project list and listener machine ids; the auth service starts only with both lists, and a hub requires them beside a static user that it builds from `natsgrant` with a grant that names protected consumers by wildcard.
  Inventory ids name distinct listener durables, so two spellings of one durable cannot give it two owners.
  The shared listener-id rule refuses a reserved durable on the broker, hub and listener-start paths, even without an inventory.

- A subject family that only named writers publish (`natsgrant.ProtectedFamilies`) is denied where a grant leaves Envoy, by the auth service's answer and the hub's render, to `Host`, `Dispatch` and the four shared-listener grants, unless the grant is one of the family's writers and whatever its builder holds.
  Some of these denies are in a builder too: `Host` holds both project wake lanes, and `listenerGrant` both stream barriers.
  `natsgrant.ProtectedFamilies` states each family and its writers, and `natsgrant.Builders` each grant with these denies, so a deployment's check reads the same rows that make the denies.
  `staticcensus` judges the static users of a rendered `auth.conf` by those rows, those of the `authorization` block and of each account.
  In each block it reads, it refuses a key or a form that `infra/core` does not write, since nats-server reads more forms than the census does and one passed over could hide a publisher.
  A key the render gains there is added to the census too.
  `natsgrant.DeniedFamilies` computes from the two which families every grant but a writer's refuses, for a check outside this repository.
  An entry of `natsgrant.Builders` lacks the protected-consumer denies, which come from a deployment's own lists.

- The listener derives key-based storage ids and delivery-record keys through `bus.MsgIDKey`.
  For a publisher-owned key and for the daemon's `legion-` family, the base is the dedupe key itself, followed by a content digest for a daemon outbox key; for every other key it is `envoy.caller.` followed by the key, a prefix no publisher writes.
  `ENVOY_LEGION_KEY_POLICY` stages who may publish under that family: one decision allows only the daemon's own broker token, `observe` (the default) records it on the request record line and changes no outcome, and `enforce` refuses every other caller with a retryable `403`.
  That refusal is a plain `APIError` naming `dedupe_key`, neither a capability refusal nor a publish-denied text, because the daemon's outbox finishes a row on those two and retries it under the same key on any other refusal.
  Enforcement follows evidence from real traffic that every deployed daemon's credential is allowed, because a refused notice waits in the daemon's outbox until the listener accepts it.
  A takeover copy and its withdrawal mark instead share an id containing the original frame's stream sequence, which remains readable across listener releases.
  Caller-supplied envelope keys do not change; the listener's takeover copy of a Dispatch `publish.` message uses `publish.takeover.<hex>` so a caller's earlier minted key cannot suppress it at the host.

- A topic is compared only through `contracts.TopicForms`: issue, agent and role subjects have an old and a project form.
  Go code tells a per-session form and its session only through `contracts.PerSessionFormOf`; a statement or configuration that reads one builds its pattern from the form's native prefix, or a test holds its literal to that prefix.

- The envelope, the shared constants, the Dispatch tool specs and the block schema are generated from `packages/contracts`.

- The daemon, another Go module, cannot import `internal/`, so a package it needs sits at this module's root, as `listenerwire` does, which every Go client of the listener's `/v1` API uses.

- `listenerwire/native` holds the wire contracts of native delivery (subjects, the context id, records, digests, frames, the role lease read, the calls of a role holder, the role service's chain request and answer, and the records of a session's mark) and imports the standard library alone.
  `presence` writes and reads presence records, and `positions` writes session positions, by a publish to the key's subject on a NATS connection and a read of its acknowledgement (`internal/kvpublish`), so a native session's account, which has no JetStream, writes through the same call.

- `publish` stores the daemon's state lane and agent-input family in the notification stream, over the daemon's own connection and grant.
  A publication id ends in a nonce that the daemon stores in its outbox row before the first publish, so a duplicate answer is always the row's own earlier publish.
  A row that is sent again is stored once within the stream's duplicate window, which is as long as the stream keeps a message.
  A `Refused` answer never clears and an `Outage` can: a caller drops a row only on a refusal, so an answer that could be either, such as a lost acknowledgement, is an outage.
  The first publisher on a connection owns its error handler, because the server refuses a subject outside the grant only through that handler, and the error names a subject, not a publish.
  So calls on one subject go one at a time, each behind a flush unless it takes over from an open call whose answer was certain, and every publish to such a subject goes through the package.
  A call ends at its wait even while the NATS client is stuck in a write or a dial, and the send that it leaves behind keeps the subject's turn until it ends.

- `attributiontext` owns the public pull-request attribution inputs that Dispatch reads.
  The webhook normalizer and that package use one parser, `internal/prtext`, which imports the standard library alone so intake links no Dispatch implementation.
  The public package defines its own input type and converts it by value at the parser boundary.
  The parser version binds a body's carried inputs to the rules that read them; a reader accepts no inputs from another version.

- Bazel's Go analysis checks Dispatch’s imports of Envoy internals and selections of raw bus handles in each production package.
  An existing exception names the exact import or member and its issue in a `//envoyboundary:allow` directive above that file’s `package` declaration.
  It does not exempt other imports or members in the file.
  Module notes separately govern imports between Dispatch packages; `cmd/dispatch-modules/baseline.txt` records existing exceptions to that order.
  Run `go run ./cmd/dispatch-modules write` after a change that can change its outputs: it writes the markers under `internal/dispatch/tables/lint-packages/` and sorts the baseline.
  Run `check --exact` to compare markers and the baseline with `write`'s output; the plain check allows a build constraint to change which files are active.
  `internal/dispatch/text` is a leaf: it imports no other package of the server.

- With no layout step, the hub's render and Cipher's placement are the single-account ones: the render declares no account and carries no step tag, and every client but the hold census's user sits in the account `BROKER_NATS_ACCOUNT` names.

- Only the hold census's grant names a `$SYS` subject, and only its user, `hold-census`, sits in `$SYS`, admitted only while the writer hold is held.

- Every grant `natsgrant` builds refuses each of the three role-lease keys its publish allow overlaps, but the held operator's own held rows on a key under a hold.
  `natsgrant.HeldAPI` does not take the rule: it keeps the denies of the grant it is given and adds none of the keys', so its held grant refuses a key only where that grant does.
  The hub's render refuses no static user over them; `envoy-infra barrier-read --role-lease-keys` refuses one that admits a key.

- No message reaches two service imports of one account, but those of a listed disjoint pair.
  A JetStream API request that a JetStream-enabled account imports from another account, other than a direct get or a pull's next, crosses under a `$JS.<alias>.API.` alias whose token no JetStream domain in reach uses, so adding a JetStream domain or a leaf node re-judges every alias.

- The intake receiver sits alone in `INTAKE`, whose families cross only from there into the account that holds each store.
  `catchup-store` sits alone in `CATCHUP_STORE`, which imports only the calls of the declaration's catch-up storage input and `$JS.API.INFO`; production's input is empty, so it has no storage import.
  The verifier judges those rows against the family table but reads only the captures the code declares.
  Neither account has JetStream, and each reaches its stores only through same-name service imports from the account that holds them.
  At the containment cut no account but `INTAKE` or `CATCHUP_STORE` and the store account's reader account imports a call of those stores, and `CLIENTS` imports none.
  At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach them, as they reach every store there.

- ENVOY_CONTROL, a store today's clients do not reach, sits in `JETSTREAM` at the first hold and in `STORE` at the containment cut, where `CLIENTS` imports of it only Dispatch's two leader reads, `$JS.API.STREAM.INFO.ENVOY_CONTROL` and `$JS.API.STREAM.MSG.GET.ENVOY_CONTROL`.
  At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach it, as they reach every store there.
  No allow of Dispatch's grant reaches a direct get of it, and from the containment cut no import into an account that holds Dispatch, fan-out or `catchup-store` does: the verifier's rule `control-direct-get` refuses each.

- The mark stores `envoy_session_marks` and `envoy_session_ends` sit in `JETSTREAM` at the first hold and `STORE` at containment, where `CLIENTS` imports none of their API, acknowledgement, flow-control or key routes.
  At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach them, as they reach every store there.
  No layout step creates either store.

- The search word counts (`search_word_counts` and `search_word_projects`, migration `20261219040000`) are kept per project, one count for every reader of the project, and rest on three facts.
  A row of a project is readable by exactly the readers of the project, apart from a node reserved for its author: `internal/dispatch/access/items.go` reduces each owned row, document and message to the project test, and no access is per document; a rule that hides a row of a project from some of its readers makes the counts wrong for those readers.
  For each project that is not on the counts' not-filled list, the counts equal an aggregate of its `search_items` rows at every commit, since statement triggers on `search_items` keep them in the transaction of each statement that writes it, whichever build or step runs it.
  Every writer of `search_items` takes `lockSearchItemsQuery`, and none runs in a person's or an agent's write.
  The stamps of the protection keys are the exception: they update `search_items` without that lock, also in a person's write, and change neither `search` nor `project_key`, which are all that a count depends on.
  So a change that adds an input of the filter through which the counts are read, a rule that hides a row of a project from some of its readers, or a writer of `search_items` adds in the same pull request what keeps the counts exact: for the input or the rule, a queue row for each item it changes or a live read of it by whatever reads the counts; for the writer, the lock, or a queue row for the worker instead.
  The code-rule analyzer `internal/lint/searchitemswriters` holds the writers of `search_items` to the lock and keeps them out of every route's path.

- A service on the hub serves only while `bus.HubGate` passes the build of the server each of its connections is on against `natsversion`'s hub rule, which names the nats-server builds that carry the fix of nats-server's `LoadLastSeq` fault and the services it checks ahead of a minimum.
  nats.go keeps no `git_commit`, so the bus's dialer keeps the first INFO line of every socket it dials, and a connection the bus did not dial cannot be checked.
  The rule lives in `natsversion`, a root package, so the daemon's module can read it too.

- Compact issue-tree cursors (`SourceArtifact` and `BranchDigest` in `internal/dispatch/api/issue_tree_branch.go`) follow a reader-first rollout: a release that reads compact checkpoints deploys to every serving process before a later release mints them, so a token handed across two builds during a roll neither replays from an empty order key nor fails branch verification.
  A cursor binds no membership snapshot across builds: a continuation served by a preceding build uses its listing and can omit ordinary documents newly included by a later build.
  Each build preserves its own complete membership, ordering and same-build continuation.

## Delegated credentials

- The secrets broker keeps verified pod-account evidence with each permanent session-to-registrar binding: the account and the URL of the issuer whose token verified it.
  Registration release ends the pod's own exchanges, not its registrar's authority to delegate for that session.
  Issuance checks the current account policy, that the account's entry names the stored issuer by the pod exchange's own rule (`identity.PodProvider.IssuerNamed`), the subject person's Dispatch hold and project visibility, and the entry's fixed session before its token-storage transaction.
  That transaction locks the permanent registration, refuses an account or issuer that changed meanwhile, and takes the ordinary claim on the subject's session name.

- `internal/ciphertoken` interprets the distinct delegated token shape and requires each service to opt in.
  Dispatch owns its route, body and project restrictions; the listener owns its direct-send restriction.
  A service that does not understand the shape refuses it rather than treating it as an ordinary session credential.

- Dispatch's existing actor record keeps the subject session as author and the acting daemon in `act`.
  Ownership and reviewer readers credit the subject, not the daemon.

## Decisions

- Envoy holds no Legion workflow policy: the daemon decides what to do, and Envoy moves events to the right session.

- `agent-secrets` runs one command with the secrets in its environment, never the shell's.
  For a secret behind the broker's airlock, the command gets a placeholder and a proxy that puts the real credential only into requests its rules allow, so the session never holds the value.

## Build and deploy

- `docker/Dockerfile` builds the Envoy image (the servers, `agent-secrets`, `envoy-probe`, `event-jobs` and the web app), `docker/merge-window.Dockerfile` the conflict worker and `docker/intake-receiver.Dockerfile` the webhook intake receiver; `.github/workflows/release-envoy-listener.yaml` publishes all three from main.

- `deploy/README.md` runs the image under Docker Compose and holds the listener's settings and operations; `infra/README.md` deploys it with Pulumi.

- A restore of the role bucket `envoy_roles` runs `envoy-listener raise-holder-epochs` after the restore and before any listener serves the restored store, so no epoch answered before the restore is answered again.

- `infra/frontdoor-tailscale/` builds the image of Dispatch's tailnet front door, and `.github/workflows/frontdoor-tailscale-image.yaml` pushes `ghcr.io/cybermonklabs/legion/frontdoor-tailscale` from main, which a `gcp:Dispatch` deployment pins as `tailscaleImage`.
  It is upstream's Tailscale image with only tailscaled rebuilt, by upstream's own Go, from upstream's source plus one patch.
  Upstream's Serve proxy asks the app for gzip on behalf of a client that sent no `Accept-Encoding` and decodes the answer under the gzip `ETag`; the patch passes the client's `Accept-Encoding`, and the app's coding and validators, through unchanged.
  A move back to upstream's image breaks each conditional read of an answer with a strong `ETag` through the front door.

## Where to start

- `docs/architecture.md`, then `cmd/listener/main.go`.

- `cmd/dispatch/main.go` and `internal/dispatch/api/routes_table.go`.

- `infra/README.md`.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module:

- `envoy.md`: Envoy, with the packages no child note claims; `envoy-listener.md`, `envoy-intake.md`, `mcp-bridge.md` and `contracts.md` describe the listener, the webhook intake receiver, the MCP bridge and the contracts.

- `envoy-infra.md`: the Pulumi components of `infra/` and the `envoy-infra` command.

- `dispatch-server.md`: the Dispatch server; each note whose `parent` chain leads to it describes one part of the server.
