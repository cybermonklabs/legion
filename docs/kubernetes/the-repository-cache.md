# The repository cache

Each repository the project uses has its own cache:
one Sandbox, `legion-<project>-cache-<owner>-<repo>-<8 hex>` (`CacheSandboxName`, `names.go`;
the hex is of the repository's name, so two repositories whose names slug alike get two caches), labelled `legion.dev/project` and `legion.dev/cache=true` and annotated `legion.dev/cache-repo: <owner>/<repo>`, which is the one place its repository is read from (`kubectl -n legion get sandbox -l legion.dev/cache`).
It is no issue's and no claim's: no tree's cleanup lists it, and nothing of it registers on the worker stream (`internal/runtime/sandbox/repocache.go`).
Its pod runs one container, `cache`, the image's `legion workspace-init cache --repo <owner>/<repo> --root /legion/cache --listen :8418 --refresh
10m0s` (`refresh_minutes`, as a duration; the backstop, below, is the command's default `--backstop 1h0m0s`), under gVisor with the operator's ServiceAccount and scheduling, or with the cache's own ServiceAccount while its bucket is on ("The bucket", below), and nothing of an agent's:
no model route, provider key or Dispatch variable.
It owns one volume, `cache-<sandbox>`, of `runtime.kubernetes.repository_cache.volume` (20Gi by default), holding a bare clone of the repository at `/legion/cache/<owner>/<repo>.git`, and a headless Service of its own name, whose DNS name resolves to the pod only while it is Ready.
Its Secret, `<sandbox>-token`, holds the implement App's reading lease on the repository's owner,
read again as every transfer from GitHub starts and brought to the current lease on the gh
refresher's minute, and the cache's own bearer token, 32 random bytes made with the Secret and
kept while it stands.
The issue pods of that repository receive the bearer token in their provisioning Secret at their launch, and the gh refresher's minute brings each live one's to the token this Secret holds then (`refreshProvisioningToken`, `internal/runtime/sandbox/ghcredential.go`), logging `sandbox runtime: repository cache token refreshed`;
no other pod has it.
So an issue pod that Kubernetes makes again with no launch, after the cache was made again or its Secret was lost and made with a new token, presents the cache's current token, which the cache would otherwise refuse with 401 (`it is not the cache whose token this pod holds`).
The walk reads this Secret, the one the cache checks each request against, never the daemon's copy in memory.
The walk reads the cache's Secret after the pod's boot Secret, once per cache a tick and again when the latest cache read yielded a usable token and a pod's boot Secret holds a different one, and it updates the boot Secret at the version it read: a launch that wrote a newer token before that read leaves a token the second read agrees with, and one that writes after it makes the update conflict.
A conflict is retried once: the walk reads the boot Secret again, and reads the cache's Secret again only when the tick's read found a usable token that the boot Secret does not hold.
The walk takes the pod's repository from the pod as it listed it, and the boot Secret records none, so a launch that moves the pod's Sandbox to another repository while a tick runs can have that tick write the old repository's lease and cache token into the new boot Secret; the next tick writes both keys for the new repository.
A cache with no Secret is passed over in silence, and a token it cannot read, or one that is not 64 lowercase hex characters, is logged once per repository a tick (`sandbox runtime: repository cache token read failed`) and left to the next tick.
The cache token and the implement App's lease are written in one update of the pod's Secret, each where it differs: a pod whose lease did not mint that tick still gets the cache's token, and a cache token the walk cannot read leaves the lease's write as it is.
Its pod carries `cluster-autoscaler.kubernetes.io/safe-to-evict: "true"` beside `karpenter.sh/do-not-disrupt: "true"`, so the cluster autoscaler can move the pod and remove its node ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)):
a Sandbox is no controller the autoscaler knows, so without the annotation the autoscaler keeps every node a cache pod runs on;
a move makes the pod again on the same volume, in the same zone, and each `/tar` stream the move cuts fails its provision, whose issue pod the daemon makes again.
A cache pod of a release before the annotation runs another image, so the daemon replaces it with an annotated one once it serves no stream (below).

The process first fills its bare clone with `git init --bare` and a `git fetch --no-tags` of GitHub's current default branch, never with `git clone`: a clone asks GitHub for every annotated tag that points into the branch it brings, even with `--no-tags`, and the cache would then stream those tag objects.
Each refresh fetches GitHub's current default branch alone with `--no-tags`.
The first fill's fetch runs under a bound of two hours (`CacheFetchTimeout`), into a clone beside the cache's (`<repo>.git.clone-*`) that becomes the cache's clone only once the fetch ends.
Git receives the whole pack before it resolves the pack's deltas, and writes the pack's checksum only after that, so on a large repository at a small CPU limit the resolving alone can outlast the bound.
A first fill that its bound cuts, or that ends with its process, keeps the one pack git was writing and the default branch's commit that GitHub named when the fill began, in `<repo>.git.download` beside the clone, and logs `kept the <n> bytes of pack that the fill in <clone> downloaded, at <dir>, …`; a fill that finds the clone of a killed fill keeps its pack the same way before it removes that clone.
The next first fill indexes that pack with `git index-pack` under a bound of its own, 12 hours (`CacheIndexTimeout`), in place of a download: it appends the checksum where git had not written it, points the default branch at the kept commit, makes that clone the cache's, and then fetches only what GitHub added since, as a refresh does.
An index that its bound cuts keeps the pack again.
The fill drops the kept pack, logs `dropped the download kept at <dir>: <why>`, and downloads the whole branch where its kept tip cannot be read, where the pack is of another branch, where git cannot index it (a download cut before its last byte), where `git rev-list --objects` on the kept commit finds an object missing from it (a pack that lacks part of that commit's history), or where it does not hold the kept commit.
That history check runs before the clone becomes the cache's, under a 12-hour bound of its own, so the index and the check together can take 24 hours; a check that its bound cuts, or that the pod's stop interrupts, keeps the pack again, and a check that a signal stops (an out-of-memory kill) drops the pack and logs that a signal stopped git, so the fill downloads the branch rather than indexing the same pack again.
When the default branch no longer reaches the kept commit after that fetch (a force-push between the two fills), the cache narrows the clone with `git repack -a -d` before it serves it, as after a force-push on a refresh, so no pod receives objects of the history the force-push dropped.
A release without this behaviour neither reads nor removes `<repo>.git.download`: before a rollback to one, remove that directory, since a repository-sized kept pack beside a full download can fill the volume.
Before and after each fetch, the cache checks its clone under the write lock.
An unmarked older volume, or a clone holding a ref outside the branch `HEAD` names, is narrowed:
one `git update-ref --stdin` removes those refs, then `git repack -a -d` runs under
`repackTimeout` and `repackMemory`, and the cache logs
`workspace-init cache: narrowed <dir> <bytes before> <bytes after>`.
A first fill that downloads its pack, a first fill whose kept commit the default branch still reaches after its fetch, and a marked clone that already holds only that branch need no
repack; the marker beside `.legion-last-repack` records the successful default-branch-only state.
A cache without that marker is unready and serves no tar and no `/packs`.
A narrowing that repacks a clone the cache already serves makes it unready until the repack ends, and a pod waits for it as for a cache not yet narrowed: after a force-push or a rename of the default branch, or after a fetch that failed once it had written its pack, whose objects no ref reaches.
Such a narrowing, and a fresh fill, also drop the set of packs `/packs` lists ("The bucket", below), so `/packs` answers 503 until the sync after it lists the narrowed packs, and never answers a set made before the narrowing.

**When the cache fetches.**
The cache fetches when something says GitHub moved, not on a fixed timer (`fetchSchedule`, `internal/repocache/schedule.go`):

- A push notice.
  The daemon passes each `notifications.github.repository_cache` notice to the ready cache of its repository as `POST /fetch?branch=<branch>`, or with no branch for an edit, rename or transfer of the repository (`NoteRepositoryChange`, `internal/runtime/sandbox/repocache.go`).
  The cache answers a push to a branch other than its default branch, as of its last fetch, with `204` and owes nothing for it; the daemon does not filter on a health read, which a rename could leave old.

- A reader's tip.
  An issue pod names the default branch's tip it listed from GitHub in `GET /healthz?tip=<commit>` (below).

- The backstop.
  With neither, the cache fetches one hour (`--backstop`) after the last fetch began, for a notice that was lost; a backstop below `refresh_minutes` is `refresh_minutes`.

An owed fetch starts once `refresh_minutes` has passed since the last fetch began, so the cache never fetches more often than a fetch every `refresh_minutes` would.
A fetch that fails stays owed, and is tried again `refresh_minutes` after it began.
Between fetches, upkeep comes every `refresh_minutes`, as the fixed timer's turns did, and asks nothing of GitHub: it publishes the ready clone's packs to the bucket ("The bucket", below) and checks the history `/tar` streams, so a failure of either is tried again within `refresh_minutes`.
An owed or failed fetch always takes the next turn before upkeep; an upkeep already running ends first, as the timer's turn did.
The daily repack runs after a fetch, so when nothing moves it runs up to one backstop after its turn.

It serves, on port 8418:

- `GET /readyz`: 503 until the default-branch-only clone is ready, then 200, with nothing else;
  the pod's readiness probe carries no token.

- `GET /healthz`: `503 {"ready":false,…}` until the clone has been narrowed, then
  `200 {"ready":true,"defaultBranchOnly":true,…}`.
  `defaultBranchOnly` is absent on an earlier cache release, so an issue pod waits for that cache
  to be replaced rather than use a cache that still holds other branches.
  The answer also carries the repository, the default branch's name (`branch`) and head, last fetch time, bytes, active
  tar streams and the cache volume's available space and last out-of-space failures.
  With `?tip=<commit>`, a commit that `/tar` does not stream (the checked snapshot's tips, or the clone's `HEAD` where the cache keeps no snapshot, do not reach it) owes a fetch.
  Where the last fetch that ended began more than `refresh_minutes` ago, the answer waits up to 20 seconds for that fetch and the history check after it to end (`tipWait`), and while it runs answers `503 {"ready":true,…,"fetching":"<commit>"}`;
  the issue pod asks again after 10 seconds, for up to five minutes (`workspace.CacheFetchWait`), then takes the clone as it is and fetches the rest from GitHub.
  Where it began within `refresh_minutes`, the clone is as fresh as a fetch every `refresh_minutes` would keep it, and the answer comes at once.

- `POST /fetch[?branch=<branch>]`: owes a fetch and answers 202, or answers 204 and owes nothing when the branch is not the default branch the cache holds.

- `GET /tar`: the clone's refs and packs as a tar stream
  — `HEAD`, `packed-refs`, `refs/`, `objects/pack/pack-<id>.pack` and the corresponding `.idx`
  files, with no loose object or configuration.
  At most 32 streams are sent at once (`maxStreams`, `internal/repocache/server.go`).
  A request past them waits, first come first served, for one to end within its own deadline.
  Where the cache keeps the snapshot whose history it checked last ("The checked history", below), the stream is of that snapshot and names its digest in a `Legion-Verified-History` header, until the check of a newer snapshot passes; so it can be a refresh or more behind the head `/healthz` names, which the provision's delta from GitHub brings.

- `GET /packs`: served only where the cache's bucket is on ("The bucket", below): the listed set's refs, each with its file's exact bytes, and each of its packs and indexes with an address signed for it at this answer, good for 15 minutes (`workspace.PackManifest`).
  It answers 503 while the cache is not ready with its clone narrowed, as `/tar` does, while no set is listed, and when an address cannot be signed.
  A cache with no bucket serves no `/packs`: it answers the mux's plain 404 there, which names no repository.

`/tar` and `/packs` answer only a request whose `Authorization: Bearer` is the cache's own token;
any other is 401 and names nothing.
`/healthz` and `/fetch` need no token: the daemon reaches the cache at its pod's IP, where it sends no credential, and neither request can make the cache fetch more often than `refresh_minutes`; `?tip=` tells the asker only whether `/tar` streams a commit it names, and runs at most four `git merge-base` checks at once (`maxTipChecks`).
`/healthz`, `/fetch`, `/tar` and `/packs` name their repository in a `Legion-Repository` header on every
answer.
A fetch that fails is logged and tried again `refresh_minutes` after it began; a first clone or narrowing that fails
keeps the cache unready.

`workspace-init` asks the cache's health without a credential and accepts it only when it names the
expected repository and `defaultBranchOnly` is true.
It presents the cache token only for `/packs` and `/tar`, holds every received pack and index to
Git's checksums
— each file's own trailing hash over its bytes, and the pack hash the index records, which must be
that pack's
— and checks every object the refs reach is there (`git fsck --connectivity-only`) before its
clone uses it; a damaged or incomplete history fails the provision.
Where the `/tar` answer names a checked history and the clone holds exactly that history, the cache's check stands for this one and no `git fsck` runs ("The checked history", below).
A pack the tar streamed without its index is indexed here instead (`git index-pack`); from the
bucket each pack comes with its index, and none is indexed in the pod ("The bucket", below).
The clone takes the index's names on the cache's word, which trusts every writer of the cache's
indexes: `git index-pack`, which named every object by its content when `git fetch` received the
pack from GitHub; the daily `git repack -a -d` and the narrowing's, whose `pack-objects` writes new
indexes from names it already holds without hashing the objects again; the cache pod's volume; and
whoever answers at the cache's address, since the bearer token proves the pod to the cache and
nothing proves the cache to the pod.
It then fetches the clone's narrow GitHub delta with the provisioning token.
The daemon checks the cache's Service is the cache's own before it hands a pod the address and
token.

**The checked history.**
After each fetch and each upkeep, once the cache serves, and holding the lock that keeps the next fetch and repack from starting, the cache checks that every object the refs `/tar` streams reach is in the packs `/tar` streams, once for each snapshot of the clone; a long check holds back no readiness.
A snapshot is the clone's refs, `HEAD` and `packed-refs`, each by the SHA-256 of its bytes, and its packs and indexes, each by the checksum git wrote at its end, all as `/tar` streams them; its digest is the SHA-256 of that listing (`workspace.HistoryDigest`).
The check runs in a repository of exactly those files: the refs copied and the packs and indexes linked, in a directory `.legion-history-check-*` at the volume's root, which a check that fails removes, and which a new cache process removes where a killed one left it.
So a loose object of the clone, or a ref `/tar` leaves out (a name of `tmp_*` or `incoming-*`), makes no history whole that a pod would receive broken.
Where that repository holds every pack of the snapshot checked before, by name and trailing checksum, as after a fetch, which adds a pack and moves a ref, the check is `git rev-list --objects` from the new refs, with the history of the refs checked before taken as there, which reads only what the fetch added, as git's own check of a fetch does.
Otherwise (a fill, a narrowing that repacks, the daily repack, or no snapshot checked yet), or where that check fails, it is `git fsck --connectivity-only` of the whole history, under a bound of two hours.
The cache logs `checked the history of <clone> whole (<how>) in <duration>: <digest>`, where `<how>` is `the whole history` or `since <digest checked before>`.

A check that passes keeps its repository as the snapshot `/tar` streams, renamed to `.legion-verified-snapshot-<the digest's hex>` at the volume's root, and records the snapshot in `.legion-verified-history` beside `.legion-last-repack`, outside the clone; it then removes the snapshot kept before.
Each `/tar` takes the kept snapshot's files under the clone's read lock, and the switch takes the write lock, so a stream is of one snapshot whole, and a stream already sending the old one goes on reading the files it opened.
So while the cache checks a new snapshot, minutes for the whole history of a large repository, `/tar` streams the snapshot checked before with its digest, and no issue pod runs a check of its own.
The kept packs and indexes are links to the clone's, so they take no room on the volume until a repack or a fresh fill replaces the clone's, and then until the check after it passes, or at most until the next repack or the next fetch that fails for lack of space (below).
A cache pod made again on the volume streams the kept snapshot from its first answer once it is ready (`/tar` answers 503 until its first fetch has ended, as on any start), and checks what that fetch leaves as any check does.
A record it cannot read, or that is not of the shape the cache writes, is logged and ignored; a kept snapshot no record names is removed; and one whose files are not the recorded snapshot's, as one changed or removed by hand, is logged, removed and kept again from the clone while the clone is still that snapshot, at the start and at each check.
On a volume that holds the record and no kept snapshot, as one a cache of an earlier release checked, it keeps the clone's own files where the clone still holds the recorded snapshot.
A volume that takes no hard link keeps no snapshot, and the cache logs that its packs are symbolic links: `/tar` then streams the clone itself and names the digest only while the clone is the snapshot checked last.
A record the cache cannot write (a full volume, say) is logged, and the cache switches nothing: it removes the files it kept of the new snapshot, `/tar` goes on streaming the snapshot the record on the volume names, and the next check checks the new one again.
So the snapshot the cache holds is always the one the volume's record names, and every rule below sees each kept snapshot on the volume.

A check that fails records nothing and logs `the history of <clone> is not checked whole, so /tar keeps streaming the snapshot checked before, <digest>: …`, and `/tar` goes on streaming that snapshot.
A cache that keeps no snapshot logs `… so /tar vouches for none: …` there instead, and at its start `the cache keeps no snapshot of <clone> checked whole, …`; until a check passes, `/tar` streams the clone itself and names no digest, so each issue pod runs its own check, and refuses the history only where that check fails.

The cache drops the snapshot it keeps, with its record, by one of four rules, each named in the line it logs: `dropped the snapshot of <clone> checked whole, <digest>, by the <rule> rule, since <why>: /tar vouches for none until a check passes`.
Each drop costs one check window: until the next check passes, `/tar` streams the clone itself with no digest, and each issue pod that starts in that window runs `git fsck --connectivity-only` itself, minutes on a large repository.
So the count of those lines, by rule, counts the windows the drops cost.

- `rewritten`: the clone's default branch no longer reaches a ref the snapshot holds, after a force-push or a default branch renamed to another history.
  Streaming the snapshot would hand pods history the default branch dropped, as `/packs` stops answering a set made before the narrowing that follows.
  The cache asks the clone as it stands, at each fetch, before any other step of it can fail, and at its start, so a fetch cut off after it moved the branch (a cache pod replaced mid-fetch) is found by the next process before it serves; the process that was cut off forgets the snapshot at once.

- `unreadable`: git cannot answer whether the default branch reaches the snapshot, as when the clone no longer holds its history; the cache drops it rather than stream history it cannot place.

- `out-of-space`: the clone was removed because its narrowing repack ran out of space; the snapshot's links would hold the room the removal freed, and the fresh fill after it needs that room.

- `unheld`: the snapshot holds a pack or index the clone no longer does, as after a repack whose check failed, or with the clone removed, and either a repack is about to run, the daily one or a narrowing's, or a fetch, a fresh fill too, just failed for lack of space.
  A repack writes its packs beside the clone's, so the kept snapshot would hold a third set on the volume through it, and a full volume needs the room back.
  So a snapshot is held past a repack whose check failed until the next repack at most.

A fresh fill is no drop, in the process that served the clone or in one made again on a volume that holds no clone: the filled history still reaches the kept snapshot, which `/tar` streams until the fill's own check passes, and the cache asks whether it does once the fill has made the clone.

A `/tar` answer names the digest in `Legion-Verified-History` only where the snapshot it streams is the one checked, read from the bytes it streams: the refs' bytes the snapshot took and the checksum at the end of each pack and index it opened.
`workspace-init` reads the clone's history the same way once `pack-check` has held every pack and index to its checksums, and takes the cache's check only where the two digests are equal and the clone holds no ref the digest leaves out: then it logs `history=<digest> checked whole by the repository cache` after its `source=` line, and the `history-check` step runs no `git fsck`.
A clone that holds another history (a ref or a pack more, fewer or other), and an answer that names no checked history, as a cache of an earlier release sends, are checked in the pod with `git fsck --connectivity-only`; where the answer named one, the pod logs `history=<vouched> vouched for, the clone holds <its digest, or what it could not read>: git fsck checked it`.
Taking the cache's word adds nothing to what the clone trusts: it already takes every index's names on that word, from the same answer.
A `/packs` answer names no checked history, so a provision from the bucket checks the history in the pod.

The issue pods reach the cache on port 8418 at its Service's name,
`<cache>.<namespace>.svc`, the headless Service the Agent Sandbox controller makes for the cache's
Sandbox.
Since provisioning presents the cache token to whatever that name reaches, the daemon hands an
issue pod the cache's address and token only once the Service is controlled by the cache's Sandbox,
selects exactly that Sandbox's pods and is headless with no `externalName`.
Otherwise the launch waits, logs `the repository cache's Service is not the cache's` with the
Service and why, and fails at the boot timeout with no pod made and no token written.
A NetworkPolicy that isolates the namespace's pods must admit the issue pods and their caches.

`legion state --json | jq .repositories` shows them:
each `live[]` repository carries `cache` (`repo`, `sandbox`, `state` — `starting`, `cloning`, `ready`, `failing` with the kubelet's `reason`, or `refused` with the Service's
— `ready`, `address`, the cache's Service, while Ready behind its own Service, and from the last health read of the pod it runs now `head`, `lastFetchAt` and `bytes`, or `healthError`) once the cache exists, and `caches` lists the caches of repositories no live record names any more, each with `retainedUntil`.

An issue pod's launch makes its repository's cache when there is none yet.
An update round can also request the cache its replacement pod will use.
The request stays in memory until a cache pass tries to make or restart that cache, even if no live issue record names the repository.
The daemon runs a separate cache pass when the background orphan sweep starts, after boot has reconciled claims, and after each periodic orphan reconciliation, once a minute.
Each pass has one sweep interval to finish.
It visits Sandbox names in order, starting where the previous pass left off.
If a pass reaches its deadline, the daemon logs an error.
It names the last attempted Sandbox if there was one.
The next pass starts after that Sandbox and wraps around.
Boot does not wait for a cache pass.

The pass creates a missing cache (its Sandbox `Suspended`, then its Secret owned by that Sandbox, then its pod template and `Running`), and gives a cache a new pod if its pod runs another image than the daemon's, runs as a ServiceAccount other than the one a cache pod runs as now (`runtime.kubernetes.pod.service_account`, or `runtime.kubernetes.repository_cache.service_account` while the bucket is on), has ended, or was left `Suspended`, or if its Sandbox's pod template reserves other than `runtime.kubernetes.repository_cache.resources` now says, binds another bucket or account than the configuration does ("The bucket", below), or places its pod other than the daemon now would (a RuntimeClass other than `gvisor`, or a node selector or tolerations other than `runtime.kubernetes.scheduling`'s, such as the retired Legion pool's `legion.dev/pool` selector and toleration that a cache an earlier release made carries).
The Sandbox and volume stay, so a new release, a new account, a new reservation, a new bucket or a new placement costs a pod, not a clone.
The reservation, the placement and the bucket are read from the Sandbox's pod template, never from the pod, since GKE Autopilot rewrites a pod's requirements at admission and RuntimeClass admission adds the class's own node selector and tolerations to the pod, and the template is the pod the controller makes next; the account is read from the template too, and from the pod as well, where the API server keeps a named account as written and writes `default` for a pod that names none.
A pod still running is replaced only once it serves no stream:
the daemon asks its `/healthz` first, whose `streams` counts the tars it is sending or holding in its queue, and while that is above 0 it logs `repository cache pod is replaced once it serves no
stream` and leaves the pod to a later sweep, because the replacement would end every one of those tars, failing each fetch reading one and making its issue pod again.
A cache of an earlier release answers no `streams`, and one whose `/healthz` cannot be read is replaced at once, as before.
Before it sets the cache Sandbox `Running`, the daemon waits for the controller to acknowledge the current `Suspended` generation.
It then confirms that the Sandbox's pod is gone.
Both waits share the boot timeout.
During a cache pass, the pass deadline can end them earlier.
A launch whose cache cannot be made fails, naming why.
A cache that no live record, recent launch, or pending replacement request keeps in the cache set is annotated `legion.dev/cache-unused-at` at the sweep that finds it so.
The daemon keeps it for `runtime.kubernetes.repository_cache.retain_hours` (168 by default), then deletes it with its volume and Secret.
A cache that returns to the set before then loses the annotation and stays.
When the repository cache sweep sees that the project is [paused](pausing-a-project.md#pausing-a-project), it leaves caches alone so a resume can reuse their clones.
A cache operation that already passed its pause check can finish, as can a fetch in progress.
After the resume, the sweep creates missing caches and applies the ordinary retention rule.
A cache that an earlier release marked under the annotation's old name keeps the time of its first mark, the earlier of its marks that is a time:
at the first sweep after the upgrade, one whose first mark is less than one retention old has that time written under `legion.dev/cache-unused-at` and the old annotation removed, so it retires one retention after its first mark, and one whose first mark is one retention old or more is deleted at that sweep;
one none of whose marks is a time is annotated with that sweep's time and loses the old annotation, so it is kept one retention, and the sweep logs a warning naming the cache and each value (`repository cache carries no mark that is a time`).
A cache that a live record names loses the old annotation at that sweep.
Each cache that loses the old annotation is logged once, at info, with its repository, the old value and what the sweep did.
An individual cache failure, such as a refused token request, logs a warning that names the cache.
If the entire pass times out, the daemon logs the pass error instead.
The boot census refuses a Sandbox labelled `legion.dev/cache` that is not one this runtime builds (no repository annotation, or another container or claim template), by name.

**The bucket.**
`runtime.kubernetes.repository_cache.bucket` and `runtime.kubernetes.repository_cache.service_account` let the cache store packs in a bucket.
An issue pod's `workspace-init provision` downloads those packs into the new clone's `.git`, leaving the cache pod free to serve other requests.
Both are optional, and they are set together: both absent is off, and the loader refuses one without the other.
Set `bucket` to a Google Cloud Storage bucket name or to `s3://<bucket>` for Amazon S3.
The Kubernetes ServiceAccount in `service_account` belongs to the cache pods.
With both set, every cache pod runs as `service_account`, and its `cache` container alone is told the bucket, as `LEGION_REPOSITORY_CACHE_BUCKET` (`repocache.BucketEnv`).
Its argv, its Secret and its mounts are what they are without the bucket, and it mounts no ServiceAccount token: on GKE its Google identity is the Google service account that `service_account` is bound to through Workload Identity (below), whose email and tokens the node's metadata server gives the pod.
No issue pod and no controller pod runs as that account or is told the bucket.
An issue pod keeps `runtime.kubernetes.pod.service_account`, and the controller's pod keeps `runtime.kubernetes.pod.controller_service_account` where the file names one, else `pod.service_account`.
The loader refuses a `service_account` that is the account the issue pods run as (`pod.service_account`, or `default` while that is unset), since the bucket's grant to that account would reach every issue pod, and one that is `pod.controller_service_account`, since the grant would reach the controller's pod.
The cache writes each pack and its index to the bucket as its own identity, and answers an issue pod's `GET /packs`, on the bearer token `/tar` takes, with the refs and a signed address for each pack and each index, good for 15 minutes.
A reader holds no grant on the bucket at all, so the pods that can read a repository's packs are the pods that hold its cache's token, as for `/tar`.
`/tar` stays as it is.
A provision falls back to it whenever `/packs` is not served, its answer cannot be used, or a download or a check fails, so a bucket that is missing or broken never makes a provision fail.
It costs a provision at most the attempt's 15 minutes (`workspace.BucketFetchTimeout`) more than its fill took before the bucket:
a cache with no bucket answers `/packs` 404 at once, a bucket that sends nothing holds the attempt for the 5-minute low-speed bound, and one that sends slowly, or a verification that is slow, holds it for the whole 15 minutes.
That is why the fill's budget (`workspace.FetchBudget`) grew by those 15 minutes.

With the bucket on, the cache publishes its packs after each fetch that succeeds, its first clone included, and again after each repack that succeeds; a restarted cache whose first fetch fails publishes the clone it serves as it was, once that clone is narrowed, and a fetch that fails publishes the clone again where its narrowing repacked it and dropped the listed set.
Each pack and its index go to `<owner>/<repo>/objects/pack/pack-<id>.pack` and `.idx`, the owner and the repository lower-cased, created only where no object of that name exists: one already there is taken only where its size, CRC32C and SHA-256 are the file's, and never replaced.
The cache keeps one listed set, the refs and every pack with its index of one snapshot of its clone, which `/packs` answers from, and switches it to the clone's newest snapshot only once every pack and index of that snapshot is in the bucket whole.
Until then, and when an upload fails, `/packs` answers the set before, whose refs are a refresh or more older; the provision's delta from GitHub brings what they lack.
A refresh whose snapshot lists exactly the listed set's refs and objects keeps that set, so an answer being signed from it meanwhile is still served.
A pack in the clone without its index, or an index without its pack, which a killed git can leave and git reads nothing of, is left out of the set and not uploaded, logged once by the process, while the rest of the snapshot is listed; no object of its name is deleted from the bucket while the clone holds it.
Each publication is bounded by the shorter of `refresh_minutes` and 30 minutes, and a failure, a bucket the cache cannot open included, is logged as `publish the packs to bucket <bucket> failed; …` and tried again at the next fetch or upkeep, while `/tar` and `/healthz` answer as they do with no bucket.
The cache leaves an object in place for at least 30 minutes after the first switch that leaves it outside both the clone and the listed set.
A restarted cache starts that clock again at its first switch.
At retirement, Google Cloud Storage deletes by generation.
Amazon S3 deletes by version ID after checking that the current object still matches the listing.
The cache leaves unversioned S3 objects in place.
It retries failed deletions at the next fetch or upkeep.
The cache deletes nothing outside its prefix, nor a name under it that is no pack or index, and a cache the daemon retires deletes nothing in the bucket, whose retention the deployment sets.
Each publication lists the bucket once, before its uploads, and uploads again each object that the listed set already names, that the set it leaves listed keeps, and that the list does not hold, whether it switches to a new set or keeps the one listed: a lifecycle rule or another writer deleted that object, and the cache logs `bucket <bucket> no longer held <object>, which the listed set names: uploaded it again`.
A list that fails is logged and tried again at the next fetch or upkeep; that publication still switches to a new snapshot, but uploads nothing again and retires nothing.
One bucket serves the caches of one project's daemon alone: an object's name (`workspace.PackPrefix`) has no part for the project, so two daemons that cache one repository in one bucket delete each other's packs, each 30 minutes after it first finds them outside its own clone and set.
A lifecycle rule of the bucket must not reach an object a set still lists: until a later publication puts the object back (one whose list of the bucket succeeds, or the first of a restarted cache), every provision of that repository fails its download of it and falls back to `/tar`.
`/packs` answers 503 while the cache is not ready with its clone narrowed, until the first set is listed, from a narrowing that repacks the clone or a fresh fill until the sync after it lists the narrowed packs, and when an address cannot be signed.
Each answer signs a fresh `GET` for each object using the cache identity.
The requested lifetime is 15 minutes.
On Amazon S3, the signing credentials can expire sooner.
An answer whose cache went unready or whose set was switched while it signed is 503 too.
An answer makes that last check and writes itself under one lock, which the cache's going unready, a narrowing's or a fresh fill's drop of the set and a switch each take, so a narrowing waits for an answer that passed the check to be written, or for its write to fail at its deadline (below), and no answer is written after a change it did not see.
The answer's write has a deadline of its own, 30 seconds (`packsWriteBound`), which bounds how long the answer holds that lock whatever its reader does: a reader that stops reading, or takes the answer slower than the deadline allows, has its write fail and its connection closed there, so it holds up a narrowing, which waits at that lock holding the lock `/tar`'s snapshots take, no longer than that.
That reader loses its answer, and a provision then fills its clone from `/tar`.
An answer is the narrowed clone's refs and one line for each pack and index, whose number holding one branch does not bound; a provision reads up to 64 MiB of it, which over the 30 seconds is about 2.1 MiB/s.
An answer that cannot set its deadline is 503 before it writes, with the same `/tar` fallback.
`/tar` has no such deadline, since its stream is long by design.
So no answer carries a set made before the clone's last narrowing, and every object a listed set names is one the narrowed default branch reaches.
`/packs` counts in no `/healthz` `streams`, and the cache logs no address, token or ref.
The cache's ServiceAccount must be bound to a Google service account through Workload Identity: the ServiceAccount carries the annotation `iam.gke.io/gcp-service-account: <email>`, the Google service account's email, and that Google service account grants `roles/iam.workloadIdentityUser` to the member `serviceAccount:<project>.svc.id.goog[<namespace>/<service_account>]`, where `<project>` is the cluster's project, `<namespace>` is `runtime.kubernetes.namespace` and `<service_account>` is `service_account`.
That Google service account needs, on the bucket, `storage.objects.list`, `storage.objects.get`, `storage.objects.create` and `storage.objects.delete`, and, on itself, `iam.serviceAccounts.signBlob` (`roles/iam.serviceAccountTokenCreator` granted to the account on itself).
A ServiceAccount bound to no Google service account holds only the pool's federated principal, which has no email address, and GKE's metadata server then names the pool itself as the pod's account ([The pod-local metadata endpoint](the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint) records what it answers).
The cache signs as the account the metadata server names (`openBucketAt`, `repocache/bucket.go`), so IAM Credentials refuses every `signBlob` it asks, even where the bucket's own grants reach that principal: `/packs` answers 503 for good, every provision fills its clone from `/tar` (`unavailable manifest: …`), and the cache's one sign of it is the failure it logs, the signing's at each answer (`sign the packs' addresses for <address>: …`), or, where the principal holds no grant on the bucket either, the publication's at each refresh (`publish the packs to bucket <bucket> failed; …`).

On Amazon EKS, associate the cache's ServiceAccount with a role scoped to the S3 bucket and its repository pack prefixes.
Keep the bucket in the Pod Identity region.
Enable S3 Versioning if the cache should retire unused packs, and allow `s3:DeleteObjectVersion` on the pack prefixes.
See [Running Legion on Amazon](https://cybermonklabs.github.io/legion/legion/running-legion-on-amazon/#serve-repository-cache-packs-from-amazon-s3).

An issue pod's `workspace-init provision` asks `/packs` once the cache is ready and `defaultBranchOnly`, presenting the cache's token, and reads the answer within one minute.
It holds the whole answer to check before it asks for any object:
the bucket is a Cloud Storage bucket name or `s3://<bucket>`;
it lists at least one ref and at least one object, as every whole set does, so a provision never takes an empty answer and then brings the whole history from GitHub as its delta;
each ref is a file a clone takes from a cache (`HEAD`, `packed-refs`, `refs/…`), outside `objects/pack/`, named once and no other ref's directory;
each object is a pack or an index of the pod's own repository, `<owner>/<repo>/objects/pack/pack-<id>.pack` or `.idx`, named once, each pack with its index and each index with its pack, with a size and a SHA-256 of 64 lower-case hex digits;
and each address is a `GET` for that object in that bucket at `https://storage.googleapis.com` or at a regional S3 endpoint.
When the cache itself is at a loopback address, the reader also accepts loopback `http://` addresses for test fixtures.
The download client carries only the signed address.
It uses no proxy and follows no redirect.
It downloads four objects at a time, with packs before indexes and larger objects first.
It checks each object's size and SHA-256 as the bytes reach the disk, stops a download at its first byte past the size, and ends one that falls below the low-speed bound of the cache's own stream (1 MiB in 5 minutes).
It then writes each ref's bytes into the clone's `.git` and checks the result as it does a tar that carried every index: each pack and its index against the checksums git wrote into them, and every object the refs reach.
It indexes no pack: each index comes from the bucket, held to the SHA-256 the cache sent.
The whole attempt, the ask of `/packs`, the downloads and the checks, has 15 minutes, the addresses' own life (`workspace.BucketFetchTimeout`), a bound of its own within the fill's budget, so an attempt that fails late leaves `/tar`'s verification and the delta from GitHub their whole bounds.
A verification that runs out of those minutes falls back to `/tar` like any other failure, with the reason `failed git verification: the bucket attempt's 15m0s bound ran out while checking the history is whole`.
A repository of a short history verifies in seconds; one of a very long history, such as firefox's, can run past the 15 minutes on a pod short of CPU.

Any failure of the attempt removes everything it wrote in the clone's `.git`, and the provision fills that `.git` from `/tar` instead, asked afresh with the cache's token, exactly as without a bucket; its log's `source=/tar reason=` line says why ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)):

- `/packs is not served`: a 404 naming no repository, from a cache with no bucket or of a release before it.

- `unavailable manifest: …`: `/packs` answered another status, such as 503 while the cache has listed no set, has not listed its narrowed packs yet, or cannot sign, or no answer came.

- `invalid manifest: …`: the answer is no manifest, lists no ref or no object, or a member of it does not hold, named.

- `failed download: …`: an object's download failed, named with what the bucket answered (with Cloud Storage's own code, such as `ExpiredToken` for an address past its life or `SignatureDoesNotMatch`), a connection cut off, a download below the low-speed bound, a redirect, or the attempt's 15 minutes run out.

- `wrong size: …` and `wrong SHA-256: …`: an object's bytes are not the ones the cache listed.

- `failed write: …`: a write of what the bucket gave to the issue's volume failed.

- `failed git verification: …`: a pack or an index whose checksums do not hold, a history the refs reach that is not whole, or a check of that history the attempt's 15 minutes ran out in.

No reason names a signed address, its query, a token, or a ref's contents.
A `/packs` that refuses the pod's token (401), and an answer that names another repository, fail the provision as a `/tar` that does so fails it, and nothing falls back.
A provision whose own context ends during the attempt ends there, and does not ask `/tar`.

A pod runs as the account it was created with for its whole life, so turning the pair on, turning it off, and a change of `bucket` alone or of `service_account` alone each give every cache one new pod, never a new clone, once its pod serves no stream (above).
Turn the pair on in this order:

1. Deploy a daemon and a worker image that carry it.
   An earlier daemon refuses either key as an unknown key, and the cache of an earlier image ignores `LEGION_REPOSITORY_CACHE_BUCKET` and serves `/tar` alone.

2. Create the bucket, the ServiceAccount that `service_account` names in the daemon's namespace, and the Google service account that ServiceAccount is bound to (above): the `iam.gke.io/gcp-service-account` annotation on the ServiceAccount, and `roles/iam.workloadIdentityUser` on the Google service account for the ServiceAccount's member.
   Give that Google service account the grants above, on the bucket and on signing its own addresses, and grant them to it alone.
   A ServiceAccount bound to no Google service account lets the cache pods start, but leaves `/packs` answering 503 and every provision on `/tar` (above).
   A ServiceAccount that does not exist keeps each replacement cache pod from starting, since the API server refuses a pod that names one: the cache's old pod is already gone, the cache stays `starting` in `legion state`, and every fresh clone of its repository waits on it.

3. Set both keys in `legion.yaml` and restart the daemon.

To turn it off, or before rolling back to a daemon that does not know the two keys, remove both keys and restart the daemon: each cache is given a pod on `runtime.kubernetes.pod.service_account` that is told no bucket, and serves `/tar` alone.
An earlier daemon refuses a `legion.yaml` that still holds either key.
The bucket's objects stay where they are, and nothing reads them until the pair is set again.

**Room on the cache's volume.**
A fetch or a repack fails for lack of space when git's error holds `No space left on device` or `Out of diskspace`, matched case-sensitively.
It also fails for lack of space when the volume has less than 1 GiB available as the step fails, because git reports a ref it could not write for lack of space with neither phrase (`cannot lock ref '<ref>': unable to create directory for <path>`).
The cache reads the volume for that test before it removes the partial files, because the removal frees space.
Where that read fails, git's words alone decide.
A repack needs free space of about its clone's reachable objects: `git repack -a -d` writes them all into one new pack before it deletes the packs that pack replaces.
On 2026-11-19 one deployment's cache logged `Out of diskspace` for its repack, and then `No space left on device` for every fetch.

The cache keeps a repack's failure in `.legion-repack-out-of-space` at the volume's root (`/legion/cache`), beside `.legion-last-repack`, as one RFC 3339 UTC time and a trailing newline.
The file is outside the clone, so `/tar` never streams it.
The cache writes the file after it removes the failed repack's partial files, so the write has room.
It logs a write that fails, and keeps the failure in memory all the same.
A new cache process reads the file before it serves, so its first `/healthz` answer, the 503 one included, carries the failure.
It logs and ignores a file it cannot read or whose text is not an RFC 3339 time.
A recorded failure does not change when the cache fetches or repacks.

Kubernetes reports the bytes available on each claim through the kubelet's `kubelet_volume_stats_available_bytes` metric ([Kubernetes metrics reference](https://kubernetes.io/docs/reference/instrumentation/metrics/)).
The kube-prometheus alert on that metric is `KubePersistentVolumeFillingUp` ([its runbook](https://runbooks.prometheus-operator.dev/runbooks/kubernetes/kubepersistentvolumefillingup/)).
These standard signals see the cache's claim as they see any other claim.
Legion's own signal is the `repository-cache-room` row of [The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report).
While the row is open, the daemon's log and `legion state` name it.
`legion state` shows the room in that row alone: a cache under `repositories` carries no room field.

The remedy is to grow the cache's claim in place ([Expanding Persistent Volumes Claims](https://kubernetes.io/docs/concepts/storage/persistent-volumes/#expanding-persistent-volumes-claims)).
The claim is `cache-<sandbox>`, which the row's detail names, and its StorageClass must set `allowVolumeExpansion: true`.
Raise the claim's `spec.resources.requests.storage`, for example `kubectl -n legion patch pvc cache-<sandbox> -p '{"spec":{"resources":{"requests":{"storage":"40Gi"}}}}'`.
Then raise `runtime.kubernetes.repository_cache.volume` in `legion.yaml`.
That key sizes only the caches the daemon makes later: a cache that exists keeps its claim.
The daemon does not grow a claim itself, since it has no PVC verb ([RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs)).

After the claim grows, the next fetch that succeeds clears the fetch's failure, and fetches run as "When the cache fetches" (above) says.
A kept repack failure stays for up to 24 hours after the claim grows, until the next repack runs and succeeds.
Until then the row stays open, unless `capabilities.decided.repository-cache-room` names a reason.
