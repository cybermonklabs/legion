# The deployment's private-name rules

The leak guard can run these checks before a role writes ([Worker image](worker-image.md#worker-image)):
the shared public leak check, where one is named for the role (the deployment's `leak_check` setting in a pod, or on a pane's machine the check its operator installed), and the deployment's own private-name rules, where the deployment names a rule file (`packages/daemon/internal/leakguard`).
A pod's push that can only write to a local path gets neither: `legion leak-check pre-push` clears it before the guard runs ([Worker image](worker-image.md#worker-image)).
The `legion` binary carries no private-name rule.
A deployment names its own rule file, in gitleaks' rule format.
The operator names those two checks, which run in four combinations (a pod's push that can only write to a local path gets neither, and a pane's `git` and `jj` run no leak guard, `docs/deployment.md`):

- a shared check and a rule file named: the check runs, then the visibility read, then the rules over a public destination; in a partial clone the visibility read and the read of what the push adds come before the check (the paragraph on partial clones, below);

- a rule file and no shared check: the visibility read, then the rules over a public destination;

- a shared check and no rule file: the check alone, with no visibility read;

- neither: both checks are skipped, and the daemon logs that neither is configured.

**GitHub writes to Legion.**
In addition to those checks, `legion gh` scans text before a covered write to `cybermonklabs/legion` or its former name, `sjawhar/legion`.
It checks `pr create`, `pr edit`, `pr comment`, `pr review`, `pr revert`, `issue create`, `issue edit`, `issue comment`, close or reopen with a comment, pull request merges with a subject or body, and REST API writes to the corresponding endpoints.
It also checks REST writes that upload or delete repository contents, create Git blobs, trees, commits, tags or refs, or write merge commit text.
It decodes base64 contents, blobs, and file additions in `createCommitOnBranch`, including additions supplied as arrays of fields.
For REST fields that use a placeholder, supply the complete text with `--raw-field` instead.
It runs no GitHub CLI alias, so name the command itself.
For duplicate keys in a GraphQL JSON body, the wrapper uses the last value to select the operation and resolve its destinations, as GitHub does.
It follows graphql-ruby's block delimiters and whitespace rules.
It keeps backslashes, carriage returns within lines, and tabs after common leading spaces are removed.
When at least five quotes end a block string, GitHub keeps the first two in the value and closes the block on the next three.
If no other delimiter closes the block, GitHub can close it on the last three-quote run preceded by a backslash and keep that backslash in the value.
It refuses a comment with non-ignored text after a carriage return and before a line feed or the end of the request.
Use a line feed or a CRLF line ending to end a comment without ambiguity.
It refuses a GraphQL call if it cannot identify the operation.
On a GraphQL mutation with a match, the wrapper uses at most one read to resolve the target node IDs and named commit repositories.
It refuses an explicitly named Legion repository without a read.
It refuses the mutation unless the read proves that every destination is outside Legion.
If a typed field expands a placeholder, the wrapper also requires proof that every destination is outside Legion.
Use `--raw-field` to send the complete text instead.
The daemon's `POST /legion/v1/reviews/submit` route runs the same guard over its final review body, including the footer, and each inline comment body before creating a GitHub review.
It checks the repository the daemon currently serves, including a configured rename, with the same private-name destination policy.
An elapsed retry that creates a review runs the checks again.
A replay or recovery of a review already posted makes no GitHub write and does not run them.
A match answers `422 REVIEW_TEXT_REFUSED`; a checker setup failure answers `503 REVIEW_TEXT_CHECK_FAILED`.
Each refusal names `body` or `comments[<index>].body` and makes no GitHub write.
Other daemon GitHub writes do not gain this check.
The route uses the resolved `private_name_rules_file` and `leak_check` settings from `legion.yaml`.
At each review it reads the file that `private_name_rules_file` names, so a changed file applies to the next review without a daemon restart.
It refuses a configured shared check it cannot run and keeps the daemon's credentials out of the checker's environment.
The Legion-specific check reads `PRIVATE_NAMES_GITLEAKS_CONFIG`, or `gitleaks/private-names.toml` under `$XDG_CONFIG_HOME` if nonempty and `$HOME/.config` otherwise.
Install the deployment's rules file at that path in both the worker's and the daemon's environment before deploying this check.
An unconfigured shared check is skipped, as it is for `legion gh`; the review route does not require one.
The wrapper and the review route refuse the write if they cannot read or compile the file, or if a rule matches.
It does not print matched text.
It sends the bytes it scanned when the call supplies a file or standard input.
Supply the title and body explicitly when using `pr revert` or creating a pull request with `--fill`, `--fill-first`, or `--fill-verbose`.

Before the rules read what a push adds, the guard reads the destination's branches and tags with one `git ls-remote --heads --tags` of the URL git hands the hook, run outside the clone with no git configuration but the pod's GitHub credential settings on its command line, and the git origin's CA pair where the deployment configures one ([The deployment's git server](the-deployments-git-server.md#the-deployments-git-server)), for at most two minutes (`Guard.advertised`, `packages/daemon/internal/leakguard/held.go`).
A commit counts as one the destination holds only where the clone has a tip the destination advertises, or the update's remote commit, that reaches it, so no remote-tracking ref of the clone counts, and a read that fails refuses the push as a setup failure, exit 2.
A tag object, a blob or a tree counts as held only where the destination advertises its id, at a ref or as what a tag peels to, and the clone has it.

For a GitHub destination with a public fork parent, each commit a parent branch tip reaches also counts as held (`Guard.readParent`, `packages/daemon/internal/leakguard/parent.go`).
A commit a parent tag tip reaches counts as held if the clone has that tip.
The guard reads the destination afresh at each push, with one REST read and its own token, and the parent counts only where GitHub reports a fork whose parent is public and an anonymous `git ls-remote --heads --tags` of `https://github.com/<parent>.git` succeeds.
The parent's listing and fetch send no credential and read no configuration of the clone, and the lookup, the listing and the fetch each run for at most two minutes.
For each parent branch tip the clone lacks, the guard fetches every commit that tip reaches, without trees or blobs, into a scratch repository named `legion-leak-parent-…` under `$TMPDIR`.
The fetch writes nothing into the clone, and the guard fetches no parent tag tip that the clone lacks.
The guard removes that repository after the read, and one is left behind only where its removal fails or a SIGKILL, an out-of-memory kill among them, stops the guard first.

A failed read of the parent refuses nothing: the guard writes one `legion leak-check:` line on standard error, which names what failed, and reads the push without it.
Where the clone is not SHA-1, or the lookup, the listing or the check of which parent tips the clone has fails, only the destination's tips count.
Where the scratch repository's setup, the fetch or the check of the fetched tips fails, the parent tips the clone has still count.
Where listing the push's commits with the parent's tips fails, the guard lists every update again with the destination's tips alone.

The key and the variable below work the same way under `runtime: tmux` (`docs/deployment.md`, "What a pane's Dispatch credential is").

**Where the file is named.**
`private_name_rules_file` in `legion.yaml` names the file:

```yaml
private_name_rules_file: private-name-rules.toml   # relative to legion.yaml's directory
```

A relative path resolves against `legion.yaml`'s directory, and an empty value is refused (`private_name_rules_file must not be empty`).
Where the file sets no such key, `LEGION_PRIVATE_NAME_RULES_FILE` in the daemon's environment names the file.
An empty value of the variable names no file, as an unset variable does.
Where both name a file, the key wins.
A daemon of an earlier release refuses `private_name_rules_file`.
So a deployment that may roll back across this release sets the variable instead of the key.

**What the daemon does with it.**
The daemon reads the file at boot and compiles it with the guard's own loader (`readBoot`, `packages/daemon/internal/daemon/bootreads.go`, and `compilePrivateNameRules`, `privatenamerules.go`).
A file it cannot read or compile refuses the boot, and `legion config check` refuses it in the same words before any boot.
The refusal names the key or the variable, and the file.
The daemon's own branch create runs the rules boot compiled, and the review route reads the file again at each review.
Every launch carries the file's bytes as the launch secret `LEGION_PRIVATE_NAME_RULES` (`launchSecrets`, `packages/daemon/internal/daemon/launchsecrets.go`):
each worker under either runtime, and the controller under `controller: daemon`.
The runtime writes the secret to a file of the launch's own and points `LEGION_PRIVATE_NAME_RULES_FILE` at that file:
`/var/run/legion/private/g<generation>/LEGION_PRIVATE_NAME_RULES` in a pod ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), and a 0600 file under `<state_dir>/secrets` in a tmux pane, 0640 and the pane user's group where `runtime.tmux.pane_user` names one.
A role keeps the copy its launch was handed.
So a changed file reaches a role only after the daemon restarts and that role launches again.
`runtime.tmux.pane_env` may not set `LEGION_PRIVATE_NAME_RULES_FILE`.
While the deployment names a file, `runtime.kubernetes.pod.env` may not set that variable either, and no `provider_keys` entry may be named `LEGION_PRIVATE_NAME_RULES`.

**The bound.**
The guard reads at most 256 KiB of a rule file (`MaxRulesFile`, `packages/daemon/internal/leakguard/rules.go`), and the daemon refuses a longer file at boot.
A deployment's file is a few kilobytes of regular expressions.
The bound is there because the file rides every launch's start command.
Under `runtime: kubernetes` that command is one frame, and a launcher reads no frame longer than 1 MiB, so the daemon refuses a start whose frame is longer before it sends it (`checkStartFrame`, `packages/daemon/internal/runtime/sandbox/launcher.go`).
The same frame carries the role's system prompt and the launch's other files, all of it JSON-encoded, and JSON doubles each backslash of a regular expression.
A file near 1 MiB would therefore fail every launch.
The bound also refuses a pointer to a log or an image, named by mistake, rather than reading that file into memory whole.

**What the file may hold.**
What the file holds is the whole of what the guard's private-name step detects (`LoadRules`, `rules.go`).
The guard refuses a file in each of these cases, and so does the daemon at boot:

- The file is longer than 256 KiB.

- The file is no TOML.

- The file holds a key that gitleaks' rule format does not have, and the refusal names the key.
  gitleaks itself ignores an unknown key, so a misspelt `[[rule]]` would compile to no rule at all.

- The file holds an `[extend]` section.
  Write the extended rules into the file itself.

- The file holds two rules of one `id`, and gitleaks would run only the last of them.

- The file holds no rule.

- A pattern of the file does not compile.

The guard ignores `gitleaks:allow`.
A line that carries those words is scanned like any other line, so no writer can exempt a line from the deployment's rules.

**What the rules read.**
The private-name step runs only for a destination GitHub reports public, and for one the caller cannot name.
It scans each record of the write on its own, so a rule that needs two words matches only where one record holds both.
A report names a record by its label: as it was written where that is printable text of at most 200 bytes with no `\`, and otherwise as **The report** below says.
A push has these records:

- The ref name, labelled `the ref name`.

- Each annotated tag that an update's ref is at, and each tag that tag is of in turn, down to the first object that is not a tag: its name, labelled `tag <sha7> name`, its tagger, labelled `tag <sha7> tagger`, each other header, its name with its value, labelled `tag <sha7> <name>` for a name git itself writes and `tag <sha7> header` for any other, and its message, labelled `tag <sha7> message`.
  The guard asks git the type of the ref's object with `git cat-file -t` and reads each tag with `git cat-file tag`, both with `GIT_NO_LAZY_FETCH=1`, and follows a tag's first `object` and `type` lines to the next object.
  A tag that the destination advertises at a ref and that the clone has, or that the push has read already, ends the walk.

- A blob or a tree that an update's ref, or the last tag of its chain, is at, which no commit gives a path.
  A blob is read as the lines of an added file, each labelled `blob <sha7>`, and a tree as a root commit's files are, against the tree that holds nothing: each path it holds, and each line of each of its files, labelled by the path.
  The rules of an added line below hold for both: a blob whose first 8,000 bytes hold a zero byte adds no line, since no path gives it an attribute, and a text blob or a text file of a tree above 32 MiB refuses the push as a setup failure that names it, its size and the bound, and `legion leak-check pre-push` exits 2.
  A blob or a tree that the destination advertises at a ref and that the clone has is not read.

- Each commit's author, committer and message, labelled `commit <sha7> author`, `commit <sha7> committer` and `commit <sha7> message`.

- Each other header of each commit, as one `git cat-file --batch` for the push answers the commit's object: its name with its value, its continuation lines joined to it, labelled `commit <sha7> <name>` for a name git itself writes (`tree`, `parent`, `author`, `committer`, `encoding`, `mergetag`, `gpgsig`, `gpgsig-sha256`) and `commit <sha7> header` for any other.
  A `tree` or `parent` line with one whole object id, and an `author` or `committer` line that holds the identity `git show` gives and a date alone, adds no record.
  So the `mergetag` header that `git merge` of a tag signed with `git tag -s` writes, which holds the whole tag with its tagger and its message, is read.

- Each added or renamed path, labelled by the path.

- Each added line, labelled by its file's path.
  The report's `on line <n>` is the line in that file.
  A commit of at most one parent is read from the blobs of the files it changes (`git cat-file --batch`).
  Every file is text unless a zero byte is in its first 8,000 bytes, which is git's own test, and a binary file adds no line.
  So `-diff`, `binary` and the rest of `.gitattributes` change nothing for a file with no zero byte, whether the pushed commit adds the file or the tree holds it already.
  A file with a zero byte is binary where git's own diff calls it binary, and text where git's diff calls it text, which its `diff` attribute, a driver's `diff.<name>.binary` or git's fallback driver `default` can do: git decides each side's blob on its own, through `git --literal-pathspecs diff-tree -r -z --numstat --no-renames <empty tree> <commit>` over the commit's paths whose blob holds a zero byte, then the same against `<commit>^` for the compared files whose blob holds one, only where the commit's file has a line left to compare, in the repository the push is made from, in more calls where the paths pass 64 KiB, and a path git prints with line counts is text.
  Those calls run with `-c core.bigFileThreshold=33554432`, so git calls a blob above the bound binary from its size where no driver decides, and with `GIT_GLOB_PATHSPECS` and `GIT_ICASE_PATHSPECS` at 0, since git refuses `--literal-pathspecs` beside either, and `GIT_NOGLOB_PATHSPECS` at 0, which git accepts beside `--literal-pathspecs` and which changes no answer there, so that the call's pathspec settings are its command line's alone.
  The guard reads no attribute of its own, and no config of its own but which remotes the clone fetches a missing object from (below), and where only the file the commit's file is compared with is binary, every line of the commit's file is added.
  A commit's records of its files come in the listing's order, the record of a path it adds or renames just before that file's line records, except the line records of the files git is asked about, which come last: first those held on the commit's file, then those held on the files it is compared with, each in the listing's order, so the order can differ from that of git's patch of the commit.
  A line is added where the file it is compared with does not hold it anywhere: the parent's file at the same path, or the file a rename moved, and nothing for an added file.
  So a line that the parent's file already holds at another place adds no record, and a pure rename or a change of mode adds none.
  A text file above 32 MiB (33,554,432 bytes), the commit's own, or the file it is compared with where the commit's file has a line to compare with it, refuses the push as a setup failure before the guard reads it: `legion leak-check pre-push` exits 2, and the message names the commit, the path, the size and the bound.
  git still reads one such file whole, for its `--numstat` line counts: one that holds a zero byte and that its `diff` attribute or its driver makes text.

A merge is read from its files, not from git's combined diff (`git diff-tree -c`), which misreads a merge of 33 parents or more.
One `git diff-tree --stdin --always -r --no-renames -z`, given one line `<merge> <parent>` for each parent, lists the paths at which the merge's file differs from each parent's, and the guard reads the paths at which it differs from every parent's.
A path at which no parent has anything is a path record, and the merge's file there is read whole; each other such file is compared with each parent's file at its path, and a line is added where none of them holds it.
The files go through the same `git cat-file --batch` reader, text rule and 32 MiB bound as a commit's, and git's own diff decides a parent's file with a zero byte against that parent.
A text file above the bound, the merge's own, or a parent's file it is compared with where the merge's file still has a line that no parent's file read before it holds, refuses the push as a setup failure before the guard reads it: `legion leak-check pre-push` exits 2, and the message names the merge, the path, the size and the bound.
A merge's records come in the same order as a commit's, its listing being its diff against its first parent.

In a partial clone, such as a `git clone --filter=blob:none`, git fetches a file the clone lacks when a read asks for it, one fetch from the clone's promisor remote for each file; the shared check reads the push's files too, and from `leak-check-v56` fetches what its reads lack itself, in batches: one request for the older versions it compares lines against, one for each level of the destination's trees, and one for each window of up to 2,048 pushed files.
The guard reads the rule file first in any clone; where a usable one is named, it reads which remotes the clone fetches a missing object from with one `git config -z --show-scope --get-regexp` for each push that adds anything, and a push under `GIT_NO_LAZY_FETCH` reads none.
In a clone with such a promisor remote, the guard reads the destination's visibility and what the push adds before the shared check runs, and then fetches every file its reads ask for that the clone lacks, in one `git fetch --stdin` from the clone's promisor remote, the fetch git itself makes for an object a read lacks (`Guard.prefetch`, `packages/daemon/internal/leakguard/prefetch.go`).
The shared check and the guard's own reads then find those files present.
The shared check can fetch a tip of the destination the clone lacks, such as its default branch's, so after it the guard reads again which advertised tips the clone holds and, where that changed, keeps of each update only the commits that a listing with the new exclusions finds; that listing also excludes the parents of the first listing's commits that the first listing left out, so it walks no commit the first listing did not (`Guard.relistPush`): the push is read as in a clone with no promisor remote.
A failure of the visibility read or of the read of what the push adds then refuses the push before the shared check runs, where in a clone with no promisor remote it refuses it after; a rule file that cannot be used refuses it after the shared check in any clone.
The guard lists the files with its reads' own walk of the push: one `git diff-tree --stdin -r --raw -z --no-renames --root` of every commit of at most one parent, the listing above of each merge, and one `git diff-tree` of each tree a ref is at; it finds the ones the clone lacks with one `git cat-file --batch-check` under `GIT_NO_LAZY_FETCH=1`, and fetches only full object ids.
A partial clone that lacks none of the files fetches nothing.
The fetch decides nothing but a stall: the reads then read every file, and a fetch that fails prints one `legion leak-check:` line, after which the guard's own reads fetch each file the clone lacks as they read it, and the shared check fetches what its reads lack itself; a fetch the watch below stops refuses the push before the shared check runs, since the check would wait on the same promisor.

The guard's batch fetch and its read of the records are each stopped once they have gone 2 minutes with no progress: no output of a git of theirs reached the guard and no git of theirs exited, no record reached the rules, and no pack of their own arriving in the repository (`objects/pack/tmp_pack_*`) was written or finished, in that time.
The push is then refused as a setup failure, and `legion leak-check pre-push` exits 2.
git's fetch of an object a partial clone lacks has no bound of its own, so a promisor that takes the fetch and never answers would otherwise hold the push until a signal.
There the message names the promisor remote, the command that shows whether it answers, and the git that waited, such as ``this partial clone's promisor remote, origin, which git fetches each object the clone lacks from, sent nothing for 120 s; `git ls-remote origin` shows whether it answers, and the push can be made again once it does: from origin: git fetch ran 120 s and was stopped after 120 s with no answer``; with several promisor remotes it names them in the order git asks them and ends `the push can be made again once they answer`, and in a full clone it begins `no git of the read answered for 120 s`.
A fetch still receiving its pack is progress, so a slow promisor is not stopped, and neither is a read that keeps getting answers, however long the whole push takes to read.
A pack that finishes starts the 2 minutes again, since the git that asked for it may compare what it fetched before it prints: the guard looks at the pack directory every 5 seconds while it reads, and a pack of their own that one look finds written within the last 2 minutes and the next look finds gone counts, wherever its end falls, unless they made other progress between the two looks.
A pack is their own where a look finds it held open by a process of their gits' process groups, a lazy fetch's `index-pack` among them; the guard asks each process `/proc` lists for its process group and reads `/proc/<pid>/fd` of those in the groups, and a pack stays their own once `index-pack` closes it and until it is renamed.
In an object store several worktrees share, another worktree's fetch writes its own `tmp_pack_*` there, and however long it runs it delays no stop.
Where `/proc` cannot be read, or the open files of a process in their groups cannot, every `tmp_pack_*` counts at that look, and other worktrees' fetches can then delay a stop for as long as they keep coming.
A git of theirs that works for 2 minutes and prints nothing and receives no pack in that time, such as the rename detection of a commit's listing (`git diff-tree -M`) over thousands of files, is stopped as well.
A shared public leak check reads the same push, and the guard gives it no such bound: where the batch fetch fetched the files it finds them present, and where the clone still lacks one, it fetches it with no bound.

A gh call has these records:

- Each argument, labelled `the gh call's argument <i>`.
  A field given to `-f`, `--raw-field`, `-F` or `--field` of `gh api` or `gh workflow run` is two records: its value, labelled `the gh call's field <name>`, and its name, labelled `the gh call's field <name> (name)`.
  Only those two commands have field options: in every other command `-f` and `-F` mean other things (`-F` is `--body-file` in `gh pr create`), so there every argument is one record, read whole.
  An option's value is read as that option's value and never as an option of its own, so `gh api -t '-f…'` is a template, read whole.
  A `gh api` call's endpoint is also read decoded, because GitHub decodes the percent-escapes of an endpoint's path and query: it decodes a REST path, and stores a release asset's `name` and `label` query values decoded.
  Its path with its percent-escapes decoded is a record, labelled `the gh call's argument <i>, path`, and so is each value of its query, decoded as a URL query is, labelled `the gh call's argument <i>, query <key>`, and each key of its query, decoded the same way, labelled `the gh call's argument <i>, query <key> (name)`; each is a record only where decoding changes the text.
  A key is read because GitHub may store it as a name: a server that merges a query into a request's parameters, as a Rails parser does, reads `inputs%5Bnotes%5D=1` as an input named `notes`; that is not measured, since measuring it takes a write, and the read costs one record.
  A `;` inside a query value stays in the value, as GitHub keeps it (measured on `api.github.com` on 2026-11-25: `?per_page=1&x=a%62c;d` came back as the pair `x=abc%3Bd`), so such a pair is read decoded with its `;`.
  A path whose escapes do not decode is read only as written, and so is a pair of a query whose key or value does not decode.

- The call's standard input, labelled `the gh call's standard input`, and each file the call sends, labelled by its path.
  A call that only prints, such as gh's help of a command (`--help`, or a `-h` that no option of the command takes), sends nothing beside its arguments, so the guard opens no file its options name: `legion gh pr comment 1 --body-file <file> --help` passes where no file is at `<file>`, and its arguments are read as any call's are.
  A `-h` counts as help only after the command's name, where no option of the command takes it; before the command's name, a `-h` passes only as the whole argv, `gh -h`; any other `-h` there is refused, such as `gh pr -h`, `gh -R acme/widgets -h` or one with words after it, since gh can take the next word as its value and run another command (`gh -h status config set -h github.com editor x` runs `gh config set`, whose own `-h` is `--host`).

- Each JSON string of a request body (`gh api --input <file>`, `gh api --input -`, or the standard input of `gh workflow run --json`) that is exactly one JSON document, labelled `<record>, JSON <path>`, where `<record>` is the body's own label.
  An object's name is a record too, labelled `<record>, JSON <path> (name)`.
  A path of more than 8 steps is shown as its first 2 steps, `…` and its last 5, and a step longer than 64 bytes is cut there, with `…`, so a deep body's labels stay short.
  An empty string is no record, since no rule can match it.
  A body that is not exactly one JSON document is read as one record.
  A body sent to a whole URL on another host than `api.github.com`, such as a release asset uploaded to `uploads.github.com`, is read as one record, because GitHub stores it as sent.
  Where such a body is exactly one JSON document, its JSON strings are read beside that record too, because whoever parses the stored document reads each string decoded, `\u0074` as `t`.
  A call to such a URL that gives fields, no `--input` and a method other than `GET` is refused, because gh would send its fields as one JSON document that GitHub stores as sent; send the asset's bytes with `--input <file>` or `--input -`.
  With `--input`, or with the method `GET` (`-X GET` or `--method GET`, in any case), gh puts the fields in the URL's query string instead, and they are read as any field of the call is.
  A file or standard input longer than 1 MiB (1,048,576 bytes) is refused, because the guard reads no more than that of what a call sends, so a release asset past that size is refused too.

- Each string literal of a GraphQL query, labelled `<record>, GraphQL string <k>`, where `<record>` is the label of the record that holds the query.
  A `gh api` call's query is read so whatever spelling of GitHub's GraphQL endpoint the call names (`graphql`, `/graphql`, the API's full URL), and wherever the query comes from: a field, a file, a JSON body's `query`, or standard input named by `-F query=@-`.
  A query that does not lex is read as written.

Each text that a write to a public repository sends and GitHub stores and shows is read as GitHub stores it, but a release asset's file, which is read as its bytes, and a label gh takes from the name of a file a glob pattern matched, which goes unread (the last row).
The table lists each of them, what GitHub does to it before it stores it, and the records the guard reads of it; `TestEveryTextGitHubStoresIsReadAsItIsStored` (`packages/daemon/internal/leakguard/gh_fields_test.go`) holds a row for each record the table names:

| What the call sends | What GitHub stores | What the guard reads |
| --- | --- | --- |
| An argument, such as a title, a body or a tag | the text as written | `the gh call's argument <i>`, as written |
| A field of `gh api` or `gh workflow run` (`-f`, `--raw-field`, `-F`, `--field`) | the name and the value as written: gh JSON-escapes them, and GitHub stores the strings | `the gh call's field <name>` and `the gh call's field <name> (name)`, as written |
| A JSON request body sent to GitHub's REST API (`gh api --input <file>` or `--input -`) | each JSON string, its escapes decoded | `<record>, JSON <path>` and `<record>, JSON <path> (name)`, decoded |
| A body sent to a whole URL on another host than `api.github.com`, such as a release asset uploaded to `uploads.github.com` | the bytes as sent | `<record>`, as sent, and where the body is exactly one JSON document `<record>, JSON <path>` too, decoded |
| The file of a file option (`--body-file`, `--notes-file`, `--from-file`, and the `-F` that is one of them), and the file of a field's `@<path>` (`-F <name>=@<path>`, `--field <name>=@<path>`) but a GraphQL query's, which its own row covers | the text as written | the file's path, labelling its text as written |
| The dotenv file of `--env-file` (`-f`), the JSON file of `--recover`, and the key file of `gh repo deploy-key add`, `gh ssh-key add` and `gh gpg-key add` | the values, the title and body, or the key | the file's path, labelling its text as written, and for a `--recover` file each JSON string too, decoded (`<path>, JSON <path>`); like any file, one over 1 MiB is refused |
| A `gh api` endpoint's path | the path, its percent-escapes decoded | `the gh call's argument <i>, path`, decoded, beside the argument as written |
| Each pair of a `gh api` endpoint's query | the value, its percent-escapes decoded and a `;` in it kept | `the gh call's argument <i>, query <key>`, decoded with its `;`; a pair whose key or value does not decode is read only as written, in the argument |
| Each key of a `gh api` endpoint's query | the key, its percent-escapes decoded, where GitHub merges the query into the request's parameters (not measured) | `the gh call's argument <i>, query <key> (name)`, decoded; a pair whose key or value does not decode is read only as written, in the argument |
| A GraphQL query (a `query` field, a file, a JSON body's `query`, or `-F query=@-`) | each string literal, its escapes decoded | `<record>, GraphQL string <k>`, decoded |
| The inputs of `gh workflow run --json`, on standard input | each input's JSON string, its escapes decoded | `the gh call's standard input, JSON <path>`, decoded |
| A release asset of `gh release upload` or `gh release create` | the file's bytes, its name and its label | each argument as written, so an asset's path or `#label` written in an argument is read and refused as any argument is; and the kept copy of the asset's file, whole, its bytes as they are, labelled by the asset's path; an asset of more than 1,048,576 line feeds is refused before the scan, whatever the rules, because gitleaks indexes each line feed of a scan in which a rule matches, about 40 bytes each; the scan of one asset stops after 2 minutes, and the call is then refused; a label gh takes from the name of a file a glob pattern matched is in no argument and goes unread; the shared check reads the call's arguments too |

A text that `legion leak-check text` checks has two records, `the title` (its first line) and `the body` (the rest).
A path rule reads only a record's path, and only a pushed file's records carry one: its added or renamed path and each of its added lines.
A file that a gh call sends carries no path, because GitHub never sees the name the file has where the call runs.
So no label, JSON path or line number is read as a path.

**The report.**
A refusal by the private-name rules starts `LEAK CHECK: refusing <the write>: the deployment's private-name rules match it`.
Under that line it shows one line for each distinct finding among the 40 shown; a line the report already shows, such as a path rule's finding on every added line of a file, is not written again.
Each line is indented two spaces:

```text
<record>: <description>: matched "<match>" on line <n>: "<line>"
```

`<record>` is the record's label.
A character that does not print, and `\`, stands in it as Go writes it in a quoted string, so a newline in a field's name or a path cannot break the report apart either.
A label longer than 200 bytes is shown as its first 60 bytes, `…` and its last 140.
`<description>` is the description the deployment's rule gives.
`<match>` and `<line>` are Go-quoted, so a newline or a control character cannot break the report apart.
The match is cut at 200 bytes.
The line is a window of at most 120 bytes on each side of the match shown.
`…` marks each cut.
A path rule's finding stands on no line, and reads `<record>: <description>: matched the path`.
A refusal of a `gh secret` call prints no matched byte: each of its lines reads `<record>: <description>: matched [redacted] on line <n>`, as the shared check masks a credential.
A report shows at most 40 lines, and then `… and <k> more matches not shown`.
Any other report masks nothing it shows.
It shows the text because the agent that would make the write wrote it, so nothing in it is hidden from that agent; a secret's value is masked all the same, because a refusal's text can reach a log or a transcript the secret must not.
This repository's public CI never prints the guard's report.

**What the boot and a role say.**
With no file named, boot logs this line before anything that can stop the boot:

```text
daemon: the deployment names no private-name rule file (private_name_rules_file in legion.yaml, or LEGION_PRIVATE_NAME_RULES_FILE in the daemon's environment): every role's guard runs no private-name rule
```

With a file named, boot logs this line once it has read and compiled the file:

```text
daemon: the deployment's private-name rules are <path> (sha256 <hex>, <n> rules), handed to every launch
```

The sha256 is of the bytes every launch carries, so an operator can tell one version of the file from another.
`GET /legion/v1/state` shows the path, and never the rules, as `settings.private_name_rules_file`, and leaves the key out while no file is named.

Where its launch names no rule file, a role's guard runs the shared check alone, with no visibility read, except for the GitHub writes to Legion described above.
If neither check is configured, other writes pass without a scan.
`legion leak-check pre-push`, `legion leak-check text` and `legion gh` do not print a notice for an unset `LEGION_PRIVATE_NAME_RULES_FILE`.
The boot's line above says it once, in the daemon's log.
`legion gh` logs `no-rules` as the visibility source when neither rule file applies (`packages/daemon/cmd/legion/gh_reads.go`).
Where `LEGION_PRIVATE_NAME_RULES_FILE` names a file the guard cannot use (missing, unreadable, longer than 256 KiB, or refused above), the guard refuses every write it runs over as a setup failure (in a pod, every write but a push that can only write to a local path, which the pre-push hook clears first):
`LEAK CHECK SETUP ERROR: <the write>: the private-name rule file <path>, which LEGION_PRIVATE_NAME_RULES_FILE names, <why>`.
`<path>` is shown as the report shows a label, and so is every path, repository and option a setup failure of the guard names.
A deployment that named rules meant them to run, and a guard that ran none in their place would pass what they refuse.

**The operator-launched controller.**
Under `controller: operator` the daemon launches no controller, so no launch hands that controller the rules.
`legion controller start` runs Oh My Pi on top of the operator's own environment ([Operator-launched controller](operator-launched-controller.md#operator-launched-controller)).
So an operator who wants that controller's guard to run the rules exports `LEGION_PRIVATE_NAME_RULES_FILE` there.
That controller's gh tokens are the review App's read-only tokens, so no write of its gh reaches GitHub, with the rules or without them.

**Deploy order.**
A pod's guard runs the rules its daemon hands it at launch.
So each project moves its daemon to this release before its pods' image, or with it.
A rollback goes in the reverse order: the pods' image first, then the daemon.
A pod of an older image runs the rules its own `legion` binary embeds, whatever its daemon hands it.
A pod of the new image under an older daemon runs no private-name rule, and nothing says so: an older daemon logs no line about the rules, and the pod's commands print nothing of it.
A deployment that may roll back across this release names its file in `LEGION_PRIVATE_NAME_RULES_FILE`, since an older daemon refuses `private_name_rules_file`.
