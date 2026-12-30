// -*- mode: Bluespec; -*-
// Way A's smallest form: version 24 of INFRA-7053's way-a-smallest-form-md (way-a-v24.md).
// Module wayA: points 2 to 4 and 10 to 12, with fan-out's newest copy numbers as
// dispatch://INFRA-7053/comment/01287e32-209f-41ba-b592-133294817b46 gives them.
// Module wayAPaths: behind sessions and successors (point 3, "A session can be behind"; point 6, "A successor
// follows the direct name"). Module wayAMarks: fan-out's answers to a suspended session's mark (INFRA-9512).
// README.md, section "Way A", maps each variable and action to the form's points.

// The planted fault that this copy carries. "none" is the form itself; each patch under faults-wa/ changes this line.
module waFault {
  pure val FAULT = "none"
}

module wayA {
  import waFault.*

  pure val REPLICAS = Set("r1", "r2")
  pure val SESSIONS = Set("s1", "s2")
  // Topic A's messages belong to project P, which can turn private. Topic B's belong to a project that stays public.
  pure val TOPICS = Set("A", "B")

  // One step of time is 5 seconds of the store's clock, the one clock of the model: the parts of the 480 s margin
  // (dispatch://INFRA-7053/comment/9115f590-7c5c-4917-93a3-3de7492e7233) need that unit.
  pure val MIN = 12      // one minute.
  pure val LIFE = 120    // 600 s, natsgrant.MailLoginLife: the hub ends each connection of fan-out and the read service.
  pure val MAXAGE = 51840   // 72 hours: the log removes a message by its age.
  pure val AGE71 = 51120    // 71 hours: the takeover's look counts a missing message as ended by age from this age on.
  pure val HOUR = 720       // an hour: an owner that has read everything writes its place again this often.
  // The log's stored time, in SUB parts of a step: an entry takes the step's first free part, so no two entries have
  // the same stored time and each says which message it was (draft v87 point 2). The leader with a clock that is
  // behind, which gives one time twice, is not modelled. No profile writes SUB entries to the log in one step.
  pure val SUB = 16
  pure val LEADER = 4    // 20 s: a leader without a quorum still shows the old list to a read less than 20 s after
                         // the closing.
  // The 480 s margin, part by part, on fan-out's path and on the read service's send path alike:
  pure val STALL = 48    // 240 s: the machine of a hub server stands still, and the server passes on what it holds.
  pure val HANG = 31     // 155 s: a hub server hangs until its health check stops it, and passes on what it holds.
  pure val CLOCK = 12    // 60 s: the hub server's clock steps back while a program signs in, so its connection ends late.
  pure val CLOSING = 5   // 25 s: the last writes of a connection that is closing, rounding, late timers.
  pure val HOLD = STALL + HANG
  pure val MARGIN = STALL + HANG + CLOCK + CLOSING
  pure val FRESH = 12    // 60 s: a list that was not read again within this is unknown.
  // The second hop, store to session, of NATS's live push (INFRA-6722, dispatch://INFRA-7053/comment/d5691e0a): the
  // mailbox stream's leader holds the republished text up to STALL + HANG, the session's server holds it up to
  // STALL + HANG, and then queues it for a session that reads slowly up to QUEUE (160 s now; INFRA-6722 decides
  // between 160 and 1,280 s: the model's wait follows this one constant).
  pure val QUEUE = 32    // 160 s.
  // The latest store of a late copy (600 + 480 + 20 s), and the latest landing at a session (that, two holds and
  // QUEUE: 2,050 s with QUEUE at 160 s).
  pure val STORE_WAIT = LIFE + MARGIN + LEADER
  pure val FULL_WAIT = STORE_WAIT + HOLD + HOLD + QUEUE
  // The model's wait is the latest landing, not INFRA-6722's decided wait, so that nothing is spare. Fault W9 waits 5 s
  // less than the store's sum; fault W11 is today's build (the store's sum, 1,100 s); fault W10 waits 5 s less than
  // the landing's sum.
  pure val WAIT =
    if (FAULT == "no-wait") 0 else if (FAULT == "wait-without-margin") LIFE + LEADER
    else if (FAULT == "margin-short") STORE_WAIT - 1 else if (FAULT == "wait-1100") STORE_WAIT
    else if (FAULT == "live-short") FULL_WAIT - 1 else FULL_WAIT
  // The tail follower after a takeover runs the former owner's login life plus the hub margin (01287e32, step 2).
  pure val FOLLOW = if (FAULT == "short-follow") 1 else LIFE + MARGIN
  pure val NOEND = 1000000
  pure val DIRECT = -2  // "the one directly before me": a later copy of a batch.
  pure val MAX_REFUSED = 4
  // How fan-out writes its two stores. "batch" is the design before INFRA-6722's e9d01e5b: two waiting copies of a
  // session in one batch (point 3), and the rows of the sessions it touched, the slice's "right up to" m and its place
  // in one batch on the owner key (01287e32). "single" and "single-own" are single writes in both stores
  // (dispatch://INFRA-8632/comment/785d6472-6709-483d-83a2-9229c67b2e1c): each copy is one write on the session's copy
  // before, and each row, m and the place are one write each, in steps of their own. "single-own" is draft v66's form
  // (line 204): a row on the condition of its own key's last revision; it is the base. "single" is INFRA-7180's first
  // form: a row on the owner condition. The model has no session that is behind, so no mark. A patch under modes-wa/
  // changes this line to "batch" or "single".
  pure val MODE = "single-own"

  pure val BUDGET_KEYS = Set(
    "publish", "follow", "rewrite", "rights", "lose", "close", "pause", "takeover", "lost", "noquorum", "noend",
    "qstart", "logRestore", "backup", "mboxRestore", "damage", "noindex", "expire", "age", "full", "lag", "unreadable",
    "cut", "ageLog", "tick", "startLoss", "bucketLoss", "heartbeat", "rowBack", "landNoNum", "sread",
  )
  pure val PROFILES = Set(
    "twoOwners", "rights", "lateCopy", "noQuorum", "readPause", "replicaStarts", "staleLeader", "logRestore",
    "mboxRestore", "unloadable", "agedOut", "behindList", "takeoverClose", "allMeet", "leaderLag", "listEnds", "badEntry",
    "logCut",
  )
  // The profiles in which the read service runs.
  pure val READER_PROFILES = Set("readPause", "staleLeader")

  // A log entry is a message on a topic, or a session's record of its follows and rights (point 10: one record).
  // `fw`: the number of the record's first writing, which only the read service's repeat of a record (the same topics
  // and rights) keeps (draft v105); `ro`: the number of the session's record on which it rests, 0 for none (point 1).
  // `fwr`: the record carries `first_write` or `Envoy-List-Write-Before` (spec v108 R2 (1)): it was written before, as
  // the list that the read service writes back is.
  type Entry = {
    uid: int, kind: str, topic: str, sess: str, topics: Set[str], gen: int, sees: Set[str], fw: int, ro: int, fwr: bool,
  }
  // `ents` keeps every sequence of the current identity from 1; only first..last is in the log. `high` is the highest
  // sequence that the last restore kept, which the restore reports.
  type Log = { id: int, first: int, last: int, ents: int -> Entry, high: int }
  // A copy on `<sess>.<gen>`: its message's log identity and sequence, and the number of the copy before it.
  // `st` is its store time. Copies below `first` have ended by age; the stream keeps them here for the properties.
  // A gap entry (draft v87 point 2, `gapTo` > 0) lies on the same subject like a copy and names no message: `logId`,
  // `seq` and `uid` are 0. Its own fields hold the log identity, the last number that ended unread (`gapTo`), and the
  // first number that the session missed (`gapFrom`), which stands for "since when mail may be missing".
  type Copy = {
    at: int, sess: str, gen: int, logId: int, seq: int, uid: int, prev: int, st: int, gapLog: int, gapFrom: int,
    gapTo: int, topic: str,
  }
  // `damaged`: copies whose body cannot be read, which the index still knows. `noIndex`: (session, k) for a damaged
  // block of the index that holds the session's copies up to stream sequence k. While the session's newest copy lies
  // in that block, upstream NATS answers as if the subject were empty (filestore.go 9946-9963) and the hub's build an
  // error; a copy stored later lands in a block that loads. `full`: the stream has no room, and
  // refuses every append whose condition holds until room returns. `lead`: the last sequence that the stream's leader
  // has applied; after a change of leader it can lag behind confirmed copies for a moment.
  type Mbox = {
    id: int, first: int, last: int, copies: Set[Copy], damaged: Set[int], noIndex: Set[(str, int)], full: bool,
    lead: int,
  }
  // A session's key in envoy_fanout: the newest copy's number and the message that it came from, and `e`, the newest
  // entry of the session's list that fan-out had passed when it wrote the row (C30, INFRA-7180 d4276f58; the entry's
  // `uid` stands for its own number), 0 for none.
  type Key = { num: int, mlog: int, mseq: int, e: int }
  // envoy_fanout: the owner key, each session's key, and the slice's key: "right up to mailbox sequence m", and the
  // slice's place in the log; `plog` 0 says that the bucket holds no place (it came back empty, or under fault R1G the
  // slice has not started).
  // `krev`: each session key's revision, which a row of "single-own" names in its condition. `sign`: the sign that the
  // log has lost its end or its start, which the slice notes here; then no slice copies anything more or writes a
  // place (the draft, "If a store has lost confirmed writes and no server says so"). `hi`: m's record, written in the
  // same write as m. `pw`: the time of the place's last write if that write said that nothing was left to read (the
  // place was the log's last number), else -1 (draft v105). `bid`: the bucket's identity; each recovery that brings it
  // back empty gives it a new one. `gone`: the sessions whose row a fall-back took (C30), for the search's steps only;
  // no rule reads it: a row that is absent reads as ZERO, as one never written does. `began`: the log identity and the
  // number of the first place written under this bucket (spec v108, the place's `began`), (0, 0) while it holds no
  // place; a slice with no place writes it with the place it starts from.
  type Bucket = {
    rev: int, owner: str, keys: str -> Key, krev: str -> int, m: int, plog: int, pseq: int, pw: int, sign: bool,
    hi: MRec, bid: int, gone: Set[str], began: (int, int),
  }
  // m's record (draft v96 point 2): the highest log number that a copy at or below m names, under which log
  // identity, and the stored time of that message.
  type MRec = { logId: int, seq: int, t: int }
  type Backup = { taken: bool, mbox: Mbox, keys: str -> Key, m: int, plog: int, pseq: int, pw: int, hi: MRec }
  // One copy of a write, or a gap entry (`gapTo` > 0), with the fields of a Copy.
  type Item = { logId: int, seq: int, uid: int, gapLog: int, gapFrom: int, gapTo: int, topic: str }
  // A write of one copy, or of a batch of two, for one session. `stage`: in the client, at a hub server, or taken by a
  // stream that has no quorum.
  type Write = {
    wid: int, rep: str, conn: int, sess: str, gen: int, items: List[Item], cond: int, prev: int, sentAt: int,
    stage: str,
  }
  // A write in progress for one session; `cend` is the end of the connection that carried it. After a refusal,
  // `named` is the number that it named and `since` the time from which the copy read by number was "not there yet".
  // `mfl`: the highest number that the owner knew when it first sent the write, which bounds m until the write is
  // settled (INFRA-8632 aca4820c, draft v80).
  type Pend = {
    st: str, wid: int, items: List[Item], cond: int, prev: int, gen: int, cend: int, named: int, since: int, mfl: int,
  }
  // `end`: the connection's end by its login life; `late`: how much later the hub ends it, by a clock that stepped back
  // at the sign-in (0 or CLOCK). `krev`: the revision of each session key that the replica last read or wrote.
  // `rowNum`: each session's row as the owner last wrote or read it. `gto`: for each session, the last number of the
  // gap entry that the list rule at the owner's start owes it (0: none). `cmp`: the sessions whose row a new owner
  // has still to compare with the mailbox's newest number before its first write for them (C30's rule B). `owe`: the
  // sessions that are owed the missing-row gap before any copy and before the row (C30). `readE`, `readPlace` and
  // `readBegan`: what the new owner read at its takeover, from which its rule decides at its first write for a
  // session: each row's list entry, the place and `began`; each is cleared to 0 once no session in `cmp` needs it.
  type Rep = {
    role: str, paused: bool, conn: int, end: int, late: int, up: bool, idRead: bool, rev: int, knownLog: int,
    knownMbox: int, lk: bool, lpriv: bool, lat: int,
    sc: str -> int, lst: str -> Entry, key: str -> Key, krev: str -> int, pend: str -> Pend, dirty: Set[str], mseen: int,
    fpos: int, funtil: int, rowNum: str -> int, gto: str -> int, cmp: Set[str], owe: Set[str],
    readE: str -> int, readPlace: int, readBegan: (int, int),
  }
  type Answer = { sess: str, uid: int, conn: int, sgen: int }
  // A text on its way to a session's connection, which a hub server holds until it passes it on: the read service's
  // answer (`src` "read") or NATS's live push of a stored copy to the session's live name (`src` "live"). `stage`: the
  // first server ("first": the read service's server, or the mailbox stream's leader that republishes the copy), the
  // session's server ("server"), and its queue for a session that reads slowly ("queue"). A read service's text goes
  // from its first server to the session; a live push passes all three.
  type Text = { sess: str, uid: int, sgen: int, sentAt: int, src: str, stage: str }
  // `texts`: every text that hub servers hold on its way to a session, from the read service or from NATS.
  // `hbGap`: the open gap that the read service notes in each session's record (the last number that it reaches, 0:
  // none); it stays until the host has shown it, which the model never does. `hbAns`: the answer to a heartbeat that
  // the service holds in memory, the gap that it names (0: none; -1: no answer held). `bidRec`: the identity of fan-out's
  // bucket that each session's record holds (0: none noted yet); `tgap`: the open gap with a time and no number that the
  // record holds (its time; -1: none), which stays like `hbGap`.
  type Reader = {
    on: bool, paused: bool, conn: int, end: int, late: int, up: bool, lk: bool, lpriv: bool, lat: int,
    answers: Set[Answer], texts: Set[Text], hbGap: str -> int, hbAns: str -> int, bidRec: str -> int, tgap: str -> int,
  }
  // A session's token, and `place`: the mailbox number of the last entry that its program has read (C30's LossTold).
  type Tok = { gen: int, sees: Set[str], place: int }
  type Priv = { closedAt: int, counted: bool }
  // `leaks`: texts of P that reached a connection without P after P counted as private. `lateStores`: copies of P's
  // messages for a session without P stored after P counted as private, which the wait itself rules out. `cut`: the
  // messages that the log lost from its end with no server saying so; `lookFrom`: the place from which the last
  // takeover after such a loss started (-1: none yet). `cutLogs`: the log identities under which the log lost entries
  // from its end or its start. `unread`: (log identity, number) of each message that the log removed by its age
  // before the slice's stored place had passed it. `young`: (session, log identity) of each gap entry sent while the
  // message at the slice's place, below the log's first number, was less than 71 hours old. `pwt`: the time of the
  // slice's last place write that said that nothing was left to read (-1: none), as it happened, whatever a fault lets
  // the bucket keep of it. `lost`: the sessions each of whose lists a loss of the log's start took; they still follow
  // their topics. `unanswered`: those of them, and each session with a list when fan-out's bucket came back empty, that
  // have had no answer from the read service since, by a heartbeat that the service read after it; `asked`: the
  // sessions whose answer held in memory was decided while they were unanswered. `told`: (session, log identity, last
  // number) of each gap that the read service named in an answer;
  // `timeTold`: (session, log identity, time) of each gap with a time and no number that it named. `noted`: (session,
  // gap) of each gap that the service noted for the session after a loss, the last number it reaches or -1 for a gap
  // with a time; `pageMiss`: the sessions an answer or a page to which lacked, when the service decided it, a gap of
  // `noted`. `lostUnread`: the messages of `unread` when fan-out's bucket came back empty, and those that end while the
  // bucket holds no place, which fan-out no longer knows. `rowsHeld`: the values that each session's row in fan-out's
  // bucket has held, noted only while a fall-back of a row may still come (`rowBack`); `rowBackAt`: the mailbox's last
  // number at the first fall-back (-1: none). `silent`: (session, number) of each copy that ended unread and that the
  // session's program read past with no notice: no gap entry came next, and the next copy's "copy before" was its
  // place (C30's LossTold).
  type Ghost = {
    due: int -> Set[str], topic: int -> str, firstSeen: (str, int) -> List[int], repeats: Set[(str, int, int)],
    leaks: Set[(str, int)], lateStores: Set[(str, int)], refused: (str, str) -> int, alerts: int, takeoverAt: int,
    gaps: Set[(str, int, int)], cut: Set[int], lookFrom: int, cutLogs: Set[int], signLog: int,
    unread: Set[(int, int)], young: Set[(str, int)], pwt: int, lost: Set[str], unanswered: Set[str],
    told: Set[(str, int, int)], asked: Set[str], timeTold: Set[(str, int, int)], noted: Set[(str, int)],
    pageMiss: Set[str], lostUnread: Set[(int, int)], rowsHeld: str -> Set[Key], rowBackAt: int,
    silent: Set[(str, int)],
  }
  // `bad`: the log's messages that a server cannot load for now (a disk error), which come back.
  // `stored`: the time at which the log stored each entry (in SUB parts of a step), which each copy of a message and
  // m's record carry with the message (the model keeps it by the message, since it is the same in each).
  type Env = {
    profile: str, budget: str -> int, now: int, wid: int, uid: int, bad: Set[int], stored: int -> int,
  }

  var env: Env
  var log: Log
  var mbox: Mbox
  var bkt: Bucket
  var backup: Backup
  var nodes: str -> Rep
  var rd: Reader
  var wire: Set[Write]
  var ses: str -> Tok
  var priv: Priv
  // Ghost state, read by the properties and by no program.
  var ghost: Ghost

  pure def maxOf(s: Set[int]): int = s.fold(0, (a, b) => if (b > a) b else a)
  pure def min2(a: int, b: int): int = if (a < b) a else b
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def has(l: List[int], u: int): bool = l.indices().exists(i => l[i] == u)
  pure val NOLIST: Entry = {
    uid: 0, kind: "none", topic: "", sess: "", topics: Set(), gen: 0, sees: Set(), fw: 0, ro: 0, fwr: false,
  }
  pure def msgEntry(u: int, t: str): Entry = { ...NOLIST, uid: u, kind: "msg", topic: t }
  pure def listEntry(u: int, s: str, ts: Set[str], g: int, sv: Set[str], fw: int, ro: int): Entry =
    { uid: u, kind: "list", topic: "", sess: s, topics: ts, gen: g, sees: sv, fw: fw, ro: ro, fwr: false }
  pure val ZERO: Key = { num: 0, mlog: 0, mseq: 0, e: 0 }
  pure val IDLE: Pend = {
    st: "idle", wid: 0, items: [], cond: 0, prev: 0, gen: 0, cend: 0, named: 0, since: -1, mfl: NOEND,
  }
  pure val NOCOPY: Copy = {
    at: 0, sess: "", gen: 0, logId: 0, seq: 0, uid: 0, prev: 0, st: 0, gapLog: 0, gapFrom: 0, gapTo: 0, topic: "",
  }
  pure val NOREC: MRec = { logId: 0, seq: 0, t: 0 }
  // The place in the log that a copy or an item marks: its message, or the last number that an entry tells ended
  // unread.
  pure def cLog(c: Copy): int = if (c.gapTo > 0) c.gapLog else c.logId
  pure def cSeq(c: Copy): int = if (c.gapTo > 0) c.gapTo else c.seq
  pure def itLog(it: Item): int = if (it.gapTo > 0) it.gapLog else it.logId
  pure def itSeq(it: Item): int = if (it.gapTo > 0) it.gapTo else it.seq
  // A session's key after a copy or an entry at number `num` that marks (mlog, mseq). Fault GA4 leaves the mark where
  // it was at an entry: the row does not take the gap.
  // A gap entry that names no log identity (the missing-row gap, C30) keeps the key's message mark.
  pure def markKey(k: Key, num: int, gap: bool, mlog: int, mseq: int): Key =
    if (gap and (FAULT == "gap-not-in-row" or mlog == 0)) { ...k, num: num } else { ...k, num: num, mlog: mlog, mseq: mseq }
  pure def pick(cs: Set[Copy]): Copy = cs.fold(NOCOPY, (a, c) => c)
  // A text of topic A is visible to a session whose token sees P, or while P is not private in the judge's list.
  pure def visibleTo(topic: str, sv: Set[str], privP: bool): bool = topic != "A" or not(privP) or sv.contains("P")
  // The record that counts at sequence p: the newest record of s before p that the log still holds.
  pure def listIn(l: Log, s: str, p: int): Entry =
    if (p <= l.first) NOLIST
    else range(l.first, p).foldl(NOLIST, (acc, q) =>
      if (q <= l.last and l.ents.get(q).kind == "list" and l.ents.get(q).sess == s) l.ents.get(q) else acc)

  pure def budgetsOf(p: str): str -> int =
    val m =
      if (p == "twoOwners") Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1)
      else if (p == "rights") Map("publish" -> 3, "rights" -> 1, "pause" -> 1, "takeover" -> 1, "close" -> 1)
      else if (p == "lateCopy") Map("publish" -> 2, "close" -> 1, "pause" -> 1)
      else if (p == "noQuorum") Map("publish" -> 2, "close" -> 1, "pause" -> 1, "noquorum" -> 1)
      else if (p == "readPause") Map("publish" -> 2, "close" -> 1, "pause" -> 1, "noend" -> 1)
      else if (p == "replicaStarts") Map("publish" -> 2, "close" -> 1, "qstart" -> 1)
      else if (p == "staleLeader") Map("publish" -> 2, "close" -> 1, "lose" -> 1)
      else if (p == "logRestore") Map("publish" -> 3, "logRestore" -> 1, "pause" -> 1, "takeover" -> 1, "lost" -> 1)
      else if (p == "mboxRestore") Map("publish" -> 3, "backup" -> 1, "mboxRestore" -> 1, "pause" -> 1)
      else if (p == "unloadable") Map("publish" -> 3, "damage" -> 1, "noindex" -> 1, "pause" -> 1, "takeover" -> 1, "lost" -> 1)
      else if (p == "agedOut") Map("publish" -> 2, "rewrite" -> 2, "expire" -> 4, "age" -> 2)
      else if (p == "behindList") Map("publish" -> 2, "rewrite" -> 1, "expire" -> 2, "pause" -> 1, "takeover" -> 1)
      else if (p == "takeoverClose") Map("publish" -> 3, "close" -> 1, "pause" -> 1, "takeover" -> 1)
      // Two owners (a pause and a takeover), a full mailbox stream and a restore of it meet.
      else if (p == "allMeet")
        Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "full" -> 1, "backup" -> 1, "mboxRestore" -> 1)
      // Two owners, with the mailbox stream's leader lagging behind confirmed copies after a change of leader.
      else if (p == "leaderLag") Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "lag" -> 2)
      // s2 went away: its last list is not written again and ends by its age while the slice is behind, then a
      // takeover (T5).
      else if (p == "listEnds") Map("publish" -> 3, "rewrite" -> 1, "expire" -> 3, "pause" -> 1, "takeover" -> 1)
      // A message in the log that cannot be read for a while (item 10).
      else if (p == "badEntry") Map("publish" -> 3, "unreadable" -> 1, "pause" -> 1, "takeover" -> 1)
      // Two owners, and the log loses its end with no server saying so, or its start; lists written again, so that
      // entries can leave by age.
      else if (p == "logCut")
        Map("publish" -> 3, "pause" -> 1, "takeover" -> 1, "lost" -> 1, "cut" -> 1, "ageLog" -> 3, "startLoss" -> 1,
          "rewrite" -> 2)
      // Scripted runs only (no simulation picks them): two takeovers, a lost answer, and a restore of the log
      // ("singleCases"), a loss of its end with no server saying so, or a restore ("cutCases"), or messages that ended
      // by age before the slice read them, or a loss of the log's start ("gapCases").
      else if (p == "singleCases")
        Map("publish" -> 4, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "logRestore" -> 1)
      else if (p == "cutCases")
        Map("publish" -> 4, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "cut" -> 1, "ageLog" -> 3, "logRestore" -> 1,
          "rewrite" -> 2)
      else if (p == "gapCases")
        Map("publish" -> 4, "rewrite" -> 2, "pause" -> 2, "takeover" -> 2, "lost" -> 1, "ageLog" -> 4, "startLoss" -> 1)
      // The smallest profile for TLC to the end (`wayATinyTlc`, with one session by the patch sessions-wa/one.patch):
      // the log starts with s1's list alone; two messages, a list written again, one takeover, two entries leaving
      // the log by age, and one step of time (the 72 hours, or a shorter one). "tinyLoss" adds a loss of the log's
      // start and the read service's heartbeat, "tinyLost" a loss of fan-out's bucket and the heartbeat. "tinyQuiet"
      // starts with an empty log, has s1 sign in (its first list) instead of a renewal, and lets the 72 hours pass only
      // while the slice has read everything: the quiet log of draft v105. "heartbeat" is no budget: the profile has the
      // step.
      else if (p == "tiny")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1)
      else if (p == "tinyRow")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "rowBack" -> 2)
      else if (p == "tinyNoNum")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "landNoNum" -> 2)
      else if (p == "tinyLoss")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "startLoss" -> 1, "heartbeat" -> 1)
      else if (p == "tinyLost")
        Map("publish" -> 2, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "bucketLoss" -> 1, "heartbeat" -> 1)
      else if (p == "tinyQuiet")
        Map("publish" -> 2, "follow" -> 1, "takeover" -> 1, "ageLog" -> 2, "tick" -> 1, "startLoss" -> 1)
      // C30 (`initRowLoss`): a row falls back once, a takeover, the log's first entries and the session's copies end
      // by age, one more message, and the session's program reads its mailbox. "rowLossZero" lets the row fall back
      // only to "gone".
      else if (p == "rowLoss" or p == "rowLossZero")
        Map("publish" -> 1, "takeover" -> 1, "ageLog" -> 4, "tick" -> 1, "rowBack" -> 1, "age" -> 3, "sread" -> 3)
      // C30's start an hour after its stores, with fan-out's copy of 4 (`initRowLoss`): the list written again, a
      // takeover, the 72 hours, the log's first entries and the copies end, one more message, the session's reads.
      else if (p == "rowRenew")
        Map("publish" -> 1, "rewrite" -> 1, "takeover" -> 1, "ageLog" -> 4, "tick" -> 1, "rowBack" -> 1, "age" -> 3,
          "sread" -> 3)
      // The aged starts (`initRowLoss`): a takeover, the next entry and copy end, one step of time (with no "tick"
      // budget, time is not bounded), two reads.
      else if (p == "rowAged" or p == "rowAgedZero")
        Map("takeover" -> 1, "ageLog" -> 1, "age" -> 1, "tick" -> 1, "sread" -> 2)
      // Rule A's aged start (`initRowLoss`): one more message as well, so that a search reaches its end.
      else if (p == "rowAgedPub")
        Map("takeover" -> 1, "publish" -> 1, "ageLog" -> 1, "tick" -> 1, "sread" -> 2)
      // R2 (1)'s starts (`initBegan`; untimed): a takeover, one more message, the session's reads.
      else if (p == "rowBegan" or p == "rowRestored") Map("takeover" -> 1, "publish" -> 1, "sread" -> 2)
      else if (p == "rowBeganLost") Map("takeover" -> 1, "sread" -> 3)
      else if (p == "rowRestoredNew") Map("takeover" -> 1, "publish" -> 1, "sread" -> 3)
      // A session's first list, two copies, a loss of fan-out's bucket, a takeover, the 72 hours (the log keeps stored
      // times, as "ageLog" is above 0), the two copies end, one more message, one read.
      else if (p == "rowFirstLost")
        Map("publish" -> 3, "takeover" -> 1, "bucketLoss" -> 1, "ageLog" -> 1, "tick" -> 1, "age" -> 2, "sread" -> 1)
      else Map()
    BUDGET_KEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  // ---------------- Reading the state ----------------

  def allowed(k: str): bool = env.budget.get(k) > 0
  def spend(k: str): Env = { ...env, budget: env.budget.set(k, env.budget.get(k) - 1) }
  def ent(p: int): Entry = log.ents.get(p)
  def listAt(s: str, p: int): Entry = listIn(log, s, p)
  // The number of the session's newest record of the current log identity before p, also below the log's first number.
  def newestBefore(s: str, p: int): int =
    1.to(p - 1).fold(0, (a, q) => if (q > a and q <= log.last and ent(q).kind == "list" and ent(q).sess == s) q else a)
  // The list that a session follows at sequence p: the one that counts there, or, for a session each of whose lists a
  // loss of the log's start took, its newest list, which it still follows until a list of it stands again.
  def followsAt(s: str, p: int): Entry =
    if (listAt(s, p) != NOLIST or not(ghost.lost.contains(s)) or newestBefore(s, p) == 0) listAt(s, p)
    else ent(newestBefore(s, p))
  // The number of the record that listAt gives, 0 for none.
  def listNum(s: str, p: int): int =
    if (p <= log.first) 0
    else range(log.first, p).foldl(0, (acc, q) => if (q <= log.last and ent(q).kind == "list" and ent(q).sess == s) q else acc)
  def closed: bool = priv.closedAt >= 0
  def copiesOf(s: str): Set[Copy] = mbox.copies.filter(c => c.sess == s)
  def copyAt(a: int): Copy = pick(mbox.copies.filter(c => c.at == a))
  // The number that NATS has for <s>.*: copies that ended by age are gone. Upstream nats-server answers as if the
  // subject were empty while the session's newest copy lies in a block whose index cannot be loaded; the hub's build
  // with the repair of issue 9072 answers an error there, never 0 (INFRA-7052, R13). Fault U1 is upstream's answer
  // (variant G0 takes it too).
  def hidden(c: Copy): bool = mbox.noIndex.exists(d => d._1 == c.sess and c.at <= d._2)
  pure val UPSTREAM = FAULT == "upstream-zero" or FAULT == "noindex-readable"
  def indexLost(s: str): bool =
    val cs = copiesOf(s).filter(c => c.at >= mbox.first)
    cs != Set() and hidden(copyAt(maxOf(cs.map(c => c.at))))
  def natsLast(s: str): int = maxOf(copiesOf(s).filter(c => c.at >= mbox.first and not(hidden(c))).map(c => c.at))
  // Fault 2 names the copy's exact subject.
  def natsLastExact(s: str, g: int): int =
    maxOf(copiesOf(s).filter(c => c.at >= mbox.first and c.gen == g and not(hidden(c))).map(c => c.at))
  // What a leader that has applied the stream up to `lead` names for <s>.* (or for the exact subject, fault 2).
  def leaderLast(s: str, g: int): int =
    maxOf(copiesOf(s).filter(c => c.at >= mbox.first and c.at <= mbox.lead and not(hidden(c))
      and (FAULT != "exact-subject" or c.gen == g)).map(c => c.at))
  // A read of one copy by its number at the leader. It finds nothing for a copy that ended by age, one the leader has
  // not applied yet, a damaged body, or a copy in a block whose index cannot be loaded: the read by number loads the
  // same block (`LoadLastSeq` and the read by sequence both load it). Variant G0 reads through the unloadable index.
  def readAt(x: int): Copy =
    val c = copyAt(x)
    if (x < mbox.first or x > mbox.lead or mbox.damaged.contains(x) or (hidden(c) and FAULT != "noindex-readable")) NOCOPY
    else c
  def newestAt(s: str): int = maxOf(copiesOf(s).map(c => c.at))
  // The hub keeps a connection until its end, later by the clock step of its sign-in.
  def alive(me: Rep): bool = me.up and env.now < me.end + me.late
  // A write reaches a hub server on its connection until the closing connection's last writes are in.
  def canSend(me: Rep): bool = me.up and env.now <= me.end + me.late + CLOSING
  // Once the sign that the log has lost its end stands, no slice copies, writes or takes over.
  def active(me: Rep): bool = not(me.paused) and alive(me) and me.idRead and not(bkt.sign)
  def fresh(lk: bool, lat: int): bool = lk and (FAULT == "stale-list-ok" or env.now - lat <= FRESH)
  // What a read of envoy_private_projects returns: within LEADER after the closing, a leader without a quorum can
  // still show the old list to a read less than 20 s after the closing. Variant V3 lets it show the old list up to
  // and including the 20th second.
  def listRead(stale: bool): bool =
    closed and not(stale and (env.now < priv.closedAt + LEADER or (FAULT == "stale-inclusive" and env.now == priv.closedAt + LEADER)))
  def toGet(s: str, u: int): bool =
    ghost.due.get(u).contains(s) and visibleTo(ghost.topic.get(u), ses.get(s).sees, closed)
  def held(s: str, u: int): bool = copiesOf(s).exists(c => c.uid == u)

  // ---------------- Initial states ----------------

  // The slice's first start wrote its place, 0, at time 0 with the word that nothing was left to read, before the read
  // service took any list (draft v105). Fault R1G lets the read service take s1's list before the slice has a place:
  // there the bucket starts empty, and the first start is a takeover.
  action initWith(p: str, readerOn: bool): bool =
    val ents =
      if (Set("tiny", "tinyRow", "tinyNoNum", "tinyLoss", "tinyLost", "rowFirstLost").contains(p))
        Map(1 -> listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0))
      else if (p == "tinyQuiet") Map()
      else Map(
        1 -> listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0),
        2 -> listEntry(2, "s2", Set("A", "B"), 1, Set(), 2, 0),
      )
    val unstarted = FAULT == "list-before-place"
    val plog0 = if (unstarted) 0 else 1
    val pw0 = if (unstarted) -1 else 0
    val m0 = { id: 1, first: 1, last: 0, copies: Set(), damaged: Set(), noIndex: Set(), full: false, lead: 0 }
    val rep0: Rep = {
      role: "standby", paused: false, conn: 1, end: LIFE, late: 0, up: true, idRead: true, rev: 1, knownLog: 1,
      knownMbox: 1, lk: true, lpriv: false, lat: 0,
      sc: SESSIONS.mapBy(s => 1), lst: SESSIONS.mapBy(s => NOLIST), key: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => 0),
      pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: 0, fpos: 0, funtil: -1, rowNum: SESSIONS.mapBy(s => 0),
      gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(), readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
    }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: 0, wid: 0, uid: 2, bad: Set(),
        stored: if (budgetsOf(p).get("ageLog") > 0) ents.keys().mapBy(q => q - 1) else Map(),
      },
      log' = { id: 1, first: 1, last: ents.keys().size(), ents: ents, high: ents.keys().size() },
      mbox' = m0,
      bkt' = {
        rev: 1, owner: if (unstarted) "" else "r1", keys: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => 0), m: 0,
        plog: plog0, pseq: 0, pw: pw0, sign: false, hi: NOREC, bid: 1, gone: Set(), began: (plog0, 0),
      },
      backup' = { taken: false, mbox: m0, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: plog0, pseq: 0, pw: pw0, hi: NOREC },
      nodes' = Map("r1" -> (if (unstarted) rep0 else { ...rep0, role: "owner" }), "r2" -> rep0),
      rd' = {
        on: readerOn, paused: false, conn: 1, end: if (readerOn) LIFE else 0, late: 0, up: readerOn, lk: readerOn,
        lpriv: false, lat: 0, answers: Set(), texts: Set(), hbGap: SESSIONS.mapBy(s => 0), hbAns: SESSIONS.mapBy(s => -1),
        bidRec: SESSIONS.mapBy(s => if (FAULT == "bid-after-list") 0 else 1), tgap: SESSIONS.mapBy(s => -1),
      },
      wire' = Set(),
      ses' = Map("s1" -> { gen: 1, sees: Set("P"), place: 0 }, "s2" -> { gen: 1, sees: Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        due: Map(), topic: Map(), firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => []), repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, unread: Set(), young: Set(),
        pwt: pw0, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => Set()), rowBackAt: -1, silent: Set(),
        refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
      },
    }

  action initProfile(p: str): bool = initWith(p, READER_PROFILES.contains(p))
  // C30's start (profiles "rowLoss" and "rowLossZero", with one session by sessions-wa/one.patch): s1's first list at
  // 1, messages at 2, 3 and 4, and the list written again at 5, all stored 72 hours ago. Fan-out's owner r1 has copied
  // 2 and 3 (copies 1 and 2), written s1's row (2, after 1, naming list 1) and the slice's place (3), and has 4 still
  // to copy. s1's program has read nothing yet. Both replicas are connected; the read service does not run.
  // The aged starts are that state after the first steps of C30's scripted traces, so that a breadth-first search
  // reaches the rest: in "rowAged", s1's program reads copy 1 and the row falls back to 1; in "rowAgedZero", the row is
  // gone; in both, entries 1 to 3 and copies 1 and 2 then end by age, and r1, still the owner, knows nothing of it.
  // "rowRenew" is an hour after the stores, and r1 has also copied 4 (copy 3) and written the row (3) and the place
  // (4), with m = 3; list 5 is still to pass. "rowAgedPub" is rule A's start, aged, with one message to come: s1's
  // program has read copy 1, the row fell back to 1, r1 has copied 4 (copy 3) and not yet written the row (3), and
  // entries 1 to 4 and copies 1 to 3 have ended by age.
  action initRowLoss(p: str): bool =
    val aged = p == "rowAged" or p == "rowAgedZero"
    val renew = p == "rowRenew"
    val pub = p == "rowAgedPub"
    val lst1 = listEntry(1, "s1", Set("A", "B"), 1, Set("P"), 1, 0)
    val ents = Map(1 -> lst1, 2 -> msgEntry(2, "A"), 3 -> msgEntry(3, "B"), 4 -> msgEntry(4, "A"),
      5 -> listEntry(5, "s1", Set("A", "B"), 1, Set("P"), 1, 0))
    val c1 = { ...NOCOPY, at: 1, sess: "s1", gen: 1, logId: 1, seq: 2, uid: 2, prev: 0, topic: "A" }
    val c2 = { ...NOCOPY, at: 2, sess: "s1", gen: 1, logId: 1, seq: 3, uid: 3, prev: 1, topic: "B" }
    val c3 = { ...NOCOPY, at: 3, sess: "s1", gen: 1, logId: 1, seq: 4, uid: 4, prev: 2, topic: "A" }
    val k1 = { num: 1, mlog: 1, mseq: 2, e: 1 }
    val k2 = { num: 2, mlog: 1, mseq: 3, e: 1 }
    val k3 = { num: 3, mlog: 1, mseq: 4, e: 1 }
    val kr = if (renew) k3 else k2
    val row = if (p == "rowAged" or pub) k1 else if (p == "rowAgedZero") ZERO else kr
    val n = if (renew) 3 else 2
    val m1 = {
      id: 1, first: 1, last: if (pub) 3 else n, copies: if (renew or pub) Set(c1, c2, c3) else Set(c1, c2),
      damaged: Set(), noIndex: Set(), full: false, lead: if (pub) 3 else n,
    }
    val rep: Rep = {
      role: "standby", paused: false, conn: 1, end: MAXAGE + LIFE, late: 0, up: true, idRead: true, rev: 1, knownLog: 1,
      knownMbox: 1, lk: true, lpriv: false, lat: MAXAGE,
      sc: SESSIONS.mapBy(s => if (renew) 5 else 4), lst: SESSIONS.mapBy(s => if (s == "s1") lst1 else NOLIST),
      key: SESSIONS.mapBy(s => if (s == "s1") kr else ZERO), krev: SESSIONS.mapBy(s => if (s == "s1") n else 0),
      pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: n, fpos: n, funtil: -1,
      rowNum: SESSIONS.mapBy(s => if (s == "s1") n else 0), gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(),
      readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
    }
    val r1 = if (pub) {
      ...rep, role: "owner", sc: SESSIONS.mapBy(s => 5), key: SESSIONS.mapBy(s => if (s == "s1") k3 else ZERO),
      dirty: Set("s1"), mseen: 3, fpos: 3,
    } else { ...rep, role: "owner" }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: if (renew) HOUR else MAXAGE, wid: 0, uid: 5, bad: Set(),
        stored: Map(1 -> 0, 2 -> 1, 3 -> 2, 4 -> 3, 5 -> 4),
      },
      log' = { id: 1, first: if (aged) 4 else if (pub) 5 else 1, last: 5, ents: ents, high: 5 },
      mbox' = { ...m1, first: if (aged) 3 else if (pub) 4 else 1 },
      bkt' = {
        rev: 1, owner: "r1", keys: SESSIONS.mapBy(s => if (s == "s1") row else ZERO),
        krev: SESSIONS.mapBy(s => if (s == "s1") (if (aged or pub) 3 else n) else 0), m: n, plog: 1, pseq: n + 1, pw: -1,
        sign: false, hi: { logId: 1, seq: n + 1, t: n }, bid: 1, gone: if (p == "rowAgedZero") Set("s1") else Set(),
        began: (1, 0),
      },
      backup' = { taken: false, mbox: m1, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: 1, pseq: 0, pw: -1, hi: NOREC },
      nodes' = Map("r1" -> r1, "r2" -> rep),
      rd' = {
        on: false, paused: false, conn: 1, end: 0, late: 0, up: false, lk: false, lpriv: false, lat: 0, answers: Set(),
        texts: Set(), hbGap: SESSIONS.mapBy(s => 0), hbAns: SESSIONS.mapBy(s => -1), bidRec: SESSIONS.mapBy(s => 1),
        tgap: SESSIONS.mapBy(s => -1),
      },
      wire' = Set(),
      ses' = Map("s1" -> { gen: 1, sees: Set("P"), place: if (p == "rowAged" or pub) 1 else 0 },
        "s2" -> { gen: 1, sees: Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        due: Map(2 -> Set("s1"), 3 -> Set("s1"), 4 -> Set("s1")), topic: Map(2 -> "A", 3 -> "B", 4 -> "A"),
        firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => if (k._1 == "s1") (if (renew or pub) [2, 3, 4] else [2, 3]) else []),
        repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, young: Set(),
        unread: if (pub) Set((1, 4)) else Set(),
        pwt: -1, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => if (s == "s1") (if (renew) Set(k1, k2, k3) else Set(k1, k2)) else Set()),
        rowBackAt: if (aged or pub) 2 else -1,
        silent: Set(), refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
      },
    }

  // R2 (1)'s starts, with one session by sessions-wa/one.patch, in mode "single-own"; no stored times, so a copy ends
  // once its message has left the log. "rowBegan": the bucket's first place was written at 2 (`began`); s1's list 1
  // (A) rests on none, B and A come at 2 and 3, and s1's list 4 (A and B) rests on 1. Owner r1 has copied 3 (copy 1),
  // written s1's row naming list 4 and its place (4); then s1's row went, entries 1 to 3 and copy 1 ended, and s1's
  // program has read nothing. "rowBeganLost": fan-out's bucket has just come back empty, with no owner; s1's list 1
  // (A and B) rests on none, A, B and A come at 2 to 4, and the list is written again at 5, keeping its first number;
  // entries 1 to 3 have ended, and copies 1 and 2 (of 2 and 3) stand unread. "rowRestored": the log came back under
  // identity 2 with no entry kept, and the read service wrote s1's list back (A and B) at 1 (`fwr`); the bucket's place
  // and `began` name identity 1, s1's row is gone, and the copy of s1's message 2 under identity 1 ended unread.
  // "rowRestoredNew": the log came back so, and fan-out's bucket came back empty, with no owner; copies 1 and 2 (of 2
  // and 3 under identity 1) stand unread.
  action initBegan(p: str): bool =
    val began = p == "rowBegan"
    val lost = p == "rowBeganLost"
    val fresh = p == "rowRestoredNew"
    val empty = lost or fresh
    val newLog = p == "rowRestored" or fresh
    val l1 = listEntry(1, "s1", if (began) Set("A") else Set("A", "B"), 1, Set("P"), 1, 0)
    val ents =
      if (began)
        Map(1 -> l1, 2 -> msgEntry(2, "B"), 3 -> msgEntry(3, "A"), 4 -> listEntry(4, "s1", Set("A", "B"), 1, Set("P"), 4, 1))
      else if (lost)
        Map(1 -> l1, 2 -> msgEntry(2, "A"), 3 -> msgEntry(3, "B"), 4 -> msgEntry(4, "A"),
          5 -> listEntry(5, "s1", Set("A", "B"), 1, Set("P"), 1, 0))
      else Map(1 -> { ...listEntry(if (fresh) 4 else 3, "s1", Set("A", "B"), 1, Set("P"), 1, 0), fwr: true })
    val c1 = { ...NOCOPY, at: 1, sess: "s1", gen: 1, logId: 1, seq: if (began) 3 else 2, uid: if (began) 3 else 2,
      prev: 0, topic: "A" }
    val c2 = { ...NOCOPY, at: 2, sess: "s1", gen: 1, logId: 1, seq: 3, uid: 3, prev: 1, topic: "B" }
    val k4 = { num: 1, mlog: 1, mseq: 3, e: 4 }
    val m1 = {
      id: 1, first: if (empty) 1 else 2, last: if (empty) 2 else 1, copies: if (empty) Set(c1, c2) else Set(c1),
      damaged: Set(), noIndex: Set(), full: false, lead: if (empty) 2 else 1,
    }
    val rep: Rep = {
      role: "standby", paused: false, conn: 1, end: LIFE, late: 0, up: true, idRead: true, rev: if (empty) 2 else 1,
      knownLog: if (newLog) 2 else 1, knownMbox: 1, lk: true, lpriv: false, lat: 0,
      sc: SESSIONS.mapBy(s => 1), lst: SESSIONS.mapBy(s => NOLIST), key: SESSIONS.mapBy(s => ZERO),
      krev: SESSIONS.mapBy(s => 0), pend: SESSIONS.mapBy(s => IDLE), dirty: Set(), mseen: 0, fpos: 0, funtil: -1,
      rowNum: SESSIONS.mapBy(s => 0), gto: SESSIONS.mapBy(s => 0), cmp: Set(), owe: Set(),
      readE: SESSIONS.mapBy(s => 0), readPlace: 0, readBegan: (0, 0),
    }
    val r1 = if (began) {
      ...rep, role: "owner", sc: SESSIONS.mapBy(s => 5), lst: SESSIONS.mapBy(s => if (s == "s1") ents.get(4) else NOLIST),
      key: SESSIONS.mapBy(s => if (s == "s1") k4 else ZERO), krev: SESSIONS.mapBy(s => if (s == "s1") 1 else 0),
      rowNum: SESSIONS.mapBy(s => if (s == "s1") 1 else 0), mseen: 1, fpos: 1,
    } else if (empty) rep else { ...rep, role: "owner", knownLog: 1 }
    all {
      env' = {
        profile: p, budget: budgetsOf(p), now: 0, wid: 0, uid: if (lost) 5 else if (began or fresh) 4 else 3, bad: Set(),
        stored: Map(),
      },
      log' = {
        id: if (newLog) 2 else 1, first: if (began or lost) 4 else 1, last: ents.keys().size(), ents: ents,
        high: if (newLog) 0 else ents.keys().size(),
      },
      mbox' = m1,
      bkt' = {
        rev: if (empty) 2 else 1, owner: if (empty) "" else "r1", keys: SESSIONS.mapBy(s => ZERO),
        krev: SESSIONS.mapBy(s => if (s == "s1") 2 else 0), m: if (empty) 0 else 1, plog: if (empty) 0 else 1,
        pseq: if (began) 4 else if (empty) 0 else 3, pw: -1, sign: false,
        hi: if (empty) NOREC else { logId: 1, seq: c1.seq, t: c1.seq }, bid: if (empty) 2 else 1,
        gone: if (empty) Set() else Set("s1"), began: if (began) (1, 2) else if (empty) (0, 0) else (1, 0),
      },
      backup' = { taken: false, mbox: m1, keys: SESSIONS.mapBy(s => ZERO), m: 0, plog: 1, pseq: 0, pw: -1, hi: NOREC },
      nodes' = Map("r1" -> r1, "r2" -> rep),
      rd' = {
        on: false, paused: false, conn: 1, end: 0, late: 0, up: false, lk: false, lpriv: false, lat: 0, answers: Set(),
        texts: Set(), hbGap: SESSIONS.mapBy(s => 0), hbAns: SESSIONS.mapBy(s => -1), bidRec: SESSIONS.mapBy(s => 1),
        tgap: SESSIONS.mapBy(s => -1),
      },
      wire' = Set(),
      ses' = Map("s1" -> { gen: 1, sees: Set("P"), place: 0 }, "s2" -> { gen: 1, sees: Set(), place: 0 }),
      priv' = { closedAt: -1, counted: false },
      ghost' = {
        due: if (began) Map(2 -> Set(), 3 -> Set("s1")) else if (lost) Map(2 -> Set("s1"), 3 -> Set("s1"), 4 -> Set("s1"))
          else if (fresh) Map(2 -> Set("s1"), 3 -> Set("s1")) else Map(2 -> Set("s1")),
        topic: if (began) Map(2 -> "B", 3 -> "A") else if (lost) Map(2 -> "A", 3 -> "B", 4 -> "A")
          else if (fresh) Map(2 -> "A", 3 -> "B") else Map(2 -> "A"),
        firstSeen: SESSIONS.map(s => (s, 1)).mapBy(k => if (k._1 == "s1") (if (empty) [2, 3] else [c1.uid]) else []),
        repeats: Set(), leaks: Set(),
        lateStores: Set(), gaps: Set(), cut: Set(), lookFrom: -1, cutLogs: Set(), signLog: 0, unread: Set(), young: Set(),
        pwt: -1, lost: Set(), unanswered: Set(), told: Set(), asked: Set(), timeTold: Set(), noted: Set(), pageMiss: Set(),
        lostUnread: Set(), rowsHeld: SESSIONS.mapBy(s => if (s == "s1" and began) Set(k4) else Set()), rowBackAt: -1,
        silent: Set(), refused: tuples(REPLICAS, SESSIONS).mapBy(k => 0), alerts: 0, takeoverAt: -1,
      },
    }

  action keepRest: bool = all { backup' = backup, rd' = rd, ses' = ses, priv' = priv }

  // ---------------- The environment ----------------

  // A leader that lags catches up within a second or two (1.4 s seen: dispatch://INFRA-7053/comment/f179a6a2), so
  // never across a step of time. Profile "tiny" bounds the steps of time ("tick"), so that TLC can reach every state.
  def clocked: Env = if (budgetsOf(env.profile).get("tick") > 0) spend("tick") else env
  // An owner that has read everything writes its place again once an hour with the word that nothing was left to read
  // (draft v105). A step of an hour or more carries those writes of the owner that holds the owner key and is not
  // paused; no entry comes into the log during the step, so the place stays the log's last number. Fault R1H counts
  // none of them.
  def ownerRuns: bool =
    bkt.owner != "" and bkt.plog == log.id and bkt.pseq == log.last and not(bkt.sign)
      and not(nodes.get(bkt.owner).paused) and nodes.get(bkt.owner).role == "owner" and nodes.get(bkt.owner).rev == bkt.rev
  def renewed(d: int): Bucket =
    if (FAULT != "time-at-first-start" and d >= HOUR and bkt.pw >= 0 and ownerRuns) { ...bkt, pw: env.now + d } else bkt
  action tick(d: int): bool = all {
    mbox.lead == mbox.last,
    budgetsOf(env.profile).get("tick") == 0 or allowed("tick"),
    env' = { ...clocked, now: env.now + d },
    // A hub server passes on what it holds within the stall and the hang, or never; on both paths.
    wire' = wire.filter(w => w.stage != "hub" or env.now + d <= w.sentAt + HOLD),
    rd' = { ...rd, texts: rd.texts.filter(x => env.now + d <= x.sentAt + (if (x.stage == "queue") QUEUE else HOLD)) },
    log' = log, mbox' = mbox, bkt' = renewed(d), nodes' = nodes,
    ghost' = if (d >= HOUR and ghost.pwt >= 0 and ownerRuns) { ...ghost, pwt: env.now + d } else ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }

  // The profiles in which the log removes a message by its age (`ageLog`), and keeps each entry's stored time.
  // Elsewhere a message leaves the log by `expire`, which stands for its age with no time; there a message below the
  // log's first number counts as ended by age, and the entry's `uid`, distinct for each entry as a stored time is,
  // stands for its stored time.
  def timed: bool = budgetsOf(env.profile).get("ageLog") > 0
  // The stored time of the next entry of the log: the first free part of the step.
  def nextStored: int =
    val mx = env.stored.keys().fold(-1, (a, k) => max2(a, env.stored.get(k)))
    if (mx >= env.now * SUB) mx + 1 else env.now * SUB
  def stamp: int -> int = if (timed) env.stored.put(env.uid + 1, nextStored) else env.stored
  def utime(u: int): int = if (timed) env.stored.get(u) else u
  // The time that a copy names for its message. A gap entry names none; under fault GA1 it names its store time.
  def stime(c: Copy): int = if (c.gapTo > 0) c.st * SUB else utime(c.uid)

  action publish(t: str): bool =
    val u = env.uid + 1
    val q = log.last + 1
    all {
      allowed("publish"),
      log' = { ...log, last: q, ents: log.ents.put(q, msgEntry(u, t)) },
      ghost' = {
        ...ghost,
        due: ghost.due.put(u, SESSIONS.filter(s => followsAt(s, q).topics.contains(t))),
        topic: ghost.topic.put(u, t),
      },
      env' = { ...spend("publish"), uid: u, stored: stamp },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
    }

  // The log removes its first entry once it is 72 hours old: its first number rises, and nothing else changes. A
  // session's newest list stays, since it is written again every 6 hours while the session is present or marked
  // ("What stays"), so a list leaves only once a newer one of its session stands. The ghost notes a message that goes
  // before the slice's stored place has passed it, and also as one that fan-out no longer knows (`lostUnread`) if
  // fan-out's bucket holds no place then (decision (a), INFRA-8632 2f0b1449: the read service tells it).
  action ageLog: bool = all {
    allowed("ageLog"), log.first <= log.last, env.now >= env.stored.get(ent(log.first).uid) / SUB + MAXAGE,
    ent(log.first).kind != "list"
      or (log.first + 1).to(log.last).exists(q => ent(q).kind == "list" and ent(q).sess == ent(log.first).sess),
    log' = { ...log, first: log.first + 1 },
    env' = spend("ageLog"),
    ghost' =
      if (ent(log.first).kind == "msg" and not(bkt.plog == log.id and bkt.pseq >= log.first)) {
        ...ghost, unread: ghost.unread.union(Set((log.id, log.first))),
        lostUnread: if (bkt.plog == 0) ghost.lostUnread.union(Set((log.id, log.first))) else ghost.lostUnread,
      }
      else ghost,
    mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
  }

  // A session's record of follows and rights, written again: a change of topics, the renewal every 6 hours, a new hash.
  // A change rests on the session's newest record in the log (draft point 1); where the log holds none, it is a whole
  // list that rests on none. The renewal (`rewrite`) is the read service's repeat of that record, written on the
  // condition of its number, so it writes nothing where no list of the session stands: word for word, with the same
  // topics, rights and record it rests on, and the number of its first writing (draft v105); every other record has
  // its own number. Fault R2H gives the repeat its own number.
  action addRecord(k: str, s: str, ts: Set[str], tok: Tok): bool =
    val u = env.uid + 1
    val q = log.last + 1
    val b = listNum(s, q)
    val be = if (b > 0) ent(b) else NOLIST
    val repeat = k == "rewrite" and b > 0 and be.topics == ts and be.gen == tok.gen and be.sees == tok.sees
    val fw = if (repeat and FAULT != "renewal-no-first") be.fw else q
    all {
      allowed(k),
      log' = { ...log, last: q, ents: log.ents.put(q, listEntry(u, s, ts, tok.gen, tok.sees, fw, if (repeat) be.ro else b)) },
      ses' = ses.set(s, tok),
      env' = { ...spend(k), uid: u, stored: stamp },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rd' = rd, priv' = priv,
    }

  action follow(s: str, ts: Set[str]): bool = all { ts != listAt(s, log.last + 1).topics, addRecord("follow", s, ts, ses.get(s)) }
  action rewrite(s: str): bool =
    all { listAt(s, log.last + 1) != NOLIST, addRecord("rewrite", s, listAt(s, log.last + 1).topics, ses.get(s)) }
  // A change of the scope word: a new hash, the same projects. The sign-in comes only after the last connection ended.
  action rehash(s: str): bool =
    addRecord("rights", s, listAt(s, log.last + 1).topics, { ...ses.get(s), gen: ses.get(s).gen + 1 })
  // Point 10: Dispatch takes P away from s1. Its old token stops at once; it signs in again without P.
  action loseP: bool = all {
    ses.get("s1").sees.contains("P"),
    addRecord("lose", "s1", listAt("s1", log.last + 1).topics, { ...ses.get("s1"), gen: ses.get("s1").gen + 1, sees: Set() }),
  }

  // Point 11: at the closing, P's key stands in envoy_private_projects, with the store's time of the write.
  action close: bool = all {
    allowed("close"), not(closed),
    priv' = { ...priv, closedAt: env.now },
    env' = spend("close"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, rd' = rd, ses' = ses,
  }

  // The age limit removes the log's first entry. The slice is never 72 hours behind: a message goes only once the
  // slice's place has passed it. A session's newest record stays while it is present or marked, since it is written
  // again every 6 hours; an older one stays beside it while the slice has not passed the newer one ("What stays").
  // Fault L1 drops that last rule. In profile listEnds, s2 is away: its last record ends by its age once the slice's
  // stored place has passed it.
  action expire: bool =
    val e = ent(log.first)
    val newer = (log.first + 1).to(log.last).filter(q => ent(q).kind == "list" and ent(q).sess == e.sess)
    all {
      allowed("expire"), log.first <= log.last, bkt.plog == log.id,
      if (e.kind == "msg") log.first <= bkt.pseq
      else (newer != Set() and (FAULT == "list-not-kept" or newer.exists(q => q <= bkt.pseq)))
        or (env.profile == "listEnds" and e.sess == "s2" and log.first <= bkt.pseq),
      log' = { ...log, first: log.first + 1 },
      env' = spend("expire"),
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }

  // A restore of the log keeps entries up to k under a new identity and reports k. It runs while all writers are held
  // (the draft, "What happens at a loss"), so every connection ends and no write in flight lands after it. Fault X1
  // lets the writes that hub servers hold or a stream took land after it.
  action logRestore(k: int): bool = all {
    allowed("logRestore"), log.first - 1 <= k, k <= log.last,
    log' = { id: log.id + 1, first: log.first, last: k, ents: log.ents.keys().filter(q => q <= k).mapBy(q => log.ents.get(q)), high: k },
    nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
    env' = spend("logRestore"),
    mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
    wire' = if (FAULT == "log-restore-passes-writes") wire.filter(w => w.stage != "client") else Set(),
  }

  // The log loses its entries above k under the same identity, and no server says so (the draft, "If a store has lost
  // confirmed writes and no server says so"); new messages take the lost numbers. Nobody knows it but by a sign.
  action logCut(k: int): bool = all {
    allowed("cut"), log.first - 1 <= k, k < log.last,
    log' = { ...log, last: k, ents: log.ents.keys().filter(q => q <= k).mapBy(q => log.ents.get(q)) },
    ghost' = {
      ...ghost, cut: ghost.cut.union((k + 1).to(log.last).map(q => ent(q).uid)), cutLogs: ghost.cutLogs.union(Set(log.id)),
    },
    env' = spend("cut"),
    mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
  }

  // A server that lost its files leads (draft v96 point 2; INFRA-8632 81d4fa47, row 6): by NATS 2.15.4 it begins after
  // its last number, so the log's first number rises to one above its last, under the same identity and with no time,
  // as if the entries had ended by age. `ents` keeps them, as after age.
  action loseStart: bool =
    val gone = SESSIONS.filter(s => log.first.to(log.last).exists(q => ent(q).kind == "list" and ent(q).sess == s))
    all {
      allowed("startLoss"), log.first <= log.last,
      log' = { ...log, first: log.last + 1 },
      ghost' = {
        ...ghost, cutLogs: ghost.cutLogs.union(Set(log.id)), lost: ghost.lost.union(gone),
        unanswered: ghost.unanswered.union(gone),
      },
      env' = spend("startLoss"),
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, keepRest,
    }

  // Fan-out's bucket is lost and comes back empty (INFRA-8632 6cf0a935), with a new identity: no owner key, no place,
  // no rows, no m. Each write of a former owner is refused on the owner key. No session with a list has had an answer
  // from the read service since.
  action bucketLoss: bool = all {
    allowed("bucketLoss"),
    bkt' = {
      rev: bkt.rev + 1, owner: "", keys: SESSIONS.mapBy(s => ZERO), krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1),
      m: 0, plog: 0, pseq: 0, pw: -1, sign: false, hi: NOREC, bid: bkt.bid + 1, gone: Set(), began: (0, 0),
    },
    env' = spend("bucketLoss"),
    log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
    ghost' = {
      ...ghost, pwt: -1, lostUnread: ghost.unread,
      unanswered: ghost.unanswered.union(SESSIONS.filter(s => newestBefore(s, log.last + 1) > 0)),
    },
  }
  // INFRA-7052 c41cacb9, row C30: a session's row in fan-out's bucket falls back to an earlier value of its own, or is
  // gone (a new revision of the key either way). INFRA-7052's repaired check refuses a first write over a row that it
  // cannot read; it rules out neither a row that is gone nor an older one that reads well. Only the profiles with
  // "rowBack" have the step; "rowLossZero" lets the row go only. The rows there change only by fan-out's writes
  // (`rowsHeld`) and by this step.
  action rowBack(s: str, k: Key): bool = all {
    allowed("rowBack"), k == ZERO or ghost.rowsHeld.get(s).contains(k), env.profile != "rowLossZero" or k == ZERO,
    if (k == ZERO) not(bkt.gone.contains(s)) else k != bkt.keys.get(s),
    bkt' = {
      ...bkt, keys: bkt.keys.set(s, k), krev: bkt.krev.set(s, bkt.krev.get(s) + 1),
      gone: if (k == ZERO) bkt.gone.union(Set(s)) else bkt.gone.exclude(Set(s)),
    },
    env' = spend("rowBack"),
    ghost' = { ...ghost, rowBackAt: if (ghost.rowBackAt < 0) mbox.last else ghost.rowBackAt },
    log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
  }

  // A copy ends by its age. Where the log keeps stored times, that is 72 hours, which the mailbox stream may reach up
  // to an hour before the log does (INFRA-7180 d4276f58: ages in their order, with an hour of margin between the two
  // stores); elsewhere a copy ends only once its message left the log, as it is never older than its message.
  action expireCopy: bool =
    val c = copyAt(mbox.first)
    all {
      allowed("age"), mbox.first <= mbox.last,
      c == NOCOPY or (if (timed) env.now + HOUR >= c.st + MAXAGE else c.logId != log.id or c.seq < log.first),
      mbox' = { ...mbox, first: mbox.first + 1 },
      env' = spend("age"),
      log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }

  // The session's program reads its mailbox in order (profiles with "sread"): the next entry that stands above its
  // place. A gap entry tells it of a loss, and so does a copy whose "copy before" is not its place (a later copy of a
  // batch names the one directly before it). The ghost notes each copy that ended unread and was read past with
  // neither.
  action sessRead(s: str): bool =
    val p = ses.get(s).place
    val ahead = copiesOf(s).filter(c => c.at > p and c.at >= mbox.first and not(hidden(c)))
    val a = ahead.fold(mbox.last + 1, (x, c) => min2(x, c.at))
    val c = copyAt(a)
    val before = if (c.prev == DIRECT) a - 1 else c.prev
    val skipped = copiesOf(s).filter(x => x.at > p and x.at < a and x.at < mbox.first)
    all {
      allowed("sread"), ahead != Set(),
      ses' = ses.set(s, { ...ses.get(s), place: a }),
      ghost' = if (skipped != Set() and c.gapTo == 0 and before == p)
        { ...ghost, silent: ghost.silent.union(skipped.map(x => (s, x.at))) } else ghost,
      env' = spend("sread"),
      log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, rd' = rd, priv' = priv,
    }

  // A copy whose body cannot be read while the index still knows it, or an index that cannot be loaded.
  action damage(s: str): bool = all {
    allowed("damage"), natsLast(s) > 0,
    mbox' = { ...mbox, damaged: mbox.damaged.union(Set(natsLast(s))) },
    env' = spend("damage"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action loseIndex(s: str): bool = all {
    allowed("noindex"), natsLast(s) > 0,
    mbox' = { ...mbox, noIndex: mbox.noIndex.union(Set((s, mbox.last))) },
    env' = spend("noindex"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action repair: bool = all {
    mbox.damaged != Set() or mbox.noIndex != Set(),
    mbox' = { ...mbox, damaged: Set(), noIndex: Set() },
    env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // ENVOY_MAILBOXES reaches its limit, and later has room again.
  action fill: bool = all {
    allowed("full"), not(mbox.full),
    mbox' = { ...mbox, full: true },
    env' = spend("full"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action room: bool = all {
    mbox.full,
    mbox' = { ...mbox, full: false },
    env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // The mailbox stream's leader changes to a server that has not applied the newest copy yet: a read by number does not
  // find it, and the leader names its own view in a refusal, until it catches up.
  action leaderLag: bool = all {
    allowed("lag"), mbox.lead == mbox.last, mbox.last >= mbox.first,
    mbox' = { ...mbox, lead: mbox.last - 1 },
    env' = spend("lag"),
    log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action catchUp: bool = all {
    mbox.lead < mbox.last,
    mbox' = { ...mbox, lead: mbox.last },
    env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // A message of the log that a server cannot load for a while, and loads again.
  action unreadable(q: int): bool = all {
    allowed("unreadable"), q >= log.first, q <= log.last, ent(q).kind == "msg",
    env' = { ...spend("unreadable"), bad: env.bad.union(Set(q)) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action readable: bool = all {
    env.bad != Set(),
    env' = { ...env, bad: Set() },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }

  // The bucket is copied before the mailbox, so a restored m is never ahead of the restored mailbox; here both at once.
  action takeBackup: bool = all {
    allowed("backup"),
    backup' = { taken: true, mbox: mbox, keys: bkt.keys, m: bkt.m, plog: bkt.plog, pseq: bkt.pseq, pw: bkt.pw, hi: bkt.hi },
    env' = spend("backup"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    rd' = rd, ses' = ses, priv' = priv,
  }

  // The copies of a restored stream in their stored order, as a traversal of the new identity first sees them.
  def restoredOrder(s: str): List[int] =
    range(1, backup.mbox.last + 1).foldl([], (l, a) =>
      backup.mbox.copies.filter(c => c.sess == s and c.at == a and not(has(l, c.uid))).fold(l, (l2, c) => l2.append(c.uid)))

  // ENVOY_MAILBOXES goes back to the backup under a new identity, with the bucket's keys, each written again (a new
  // revision). The restore ends every connection first, and no write in flight reaches the restored stream. The owner
  // key is not rolled back. A return
  // after a lost quorum with fewer copies (T2) is a recovery that can lose confirmed writes, so it too gives a new
  // identity (the draft, "What happens at a loss"); the model takes it as this restore, from the surviving server's
  // state. Fault T2 keeps the identity.
  action mboxRestore: bool =
    val nid = if (FAULT == "same-identity") mbox.id else mbox.id + 1
    all {
      allowed("mboxRestore"), backup.taken,
      mbox' = { ...backup.mbox, id: nid, lead: backup.mbox.last },
      bkt' = { ...bkt, keys: backup.keys, krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1), m: backup.m, plog: backup.plog,
        pseq: backup.pseq, pw: backup.pw, hi: backup.hi },
      nodes' = REPLICAS.mapBy(r => { ...nodes.get(r), up: false }),
      wire' = Set(),
      ghost' = {
        ...ghost, firstSeen: SESSIONS.fold(ghost.firstSeen, (f, s) => f.put((s, nid), restoredOrder(s))), pwt: backup.pw,
      },
      env' = spend("mboxRestore"),
      log' = log, keepRest,
    }

  // ---------------- Fan-out's replicas ----------------

  action setNode(r: str, me: Rep): bool = all {
    nodes' = nodes.set(r, me),
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, ghost' = ghost, keepRest,
  }

  action pause(r: str): bool = all {
    allowed("pause"), not(nodes.get(r).paused),
    nodes' = nodes.set(r, { ...nodes.get(r), paused: true }),
    env' = spend("pause"),
    log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, ghost' = ghost, keepRest,
  }
  action resume(r: str): bool = all { nodes.get(r).paused, setNode(r, { ...nodes.get(r), paused: false }) }

  // Point 12: the connection ends for good; the next one starts with nothing in memory that was judged or read on the
  // old one. A write whose answer did not come is a lost answer, which the owner resolves before it goes on (`resolve`).
  // `late` is CLOCK when the hub server's clock stepped back at this sign-in. Fault W6 lets the client send its
  // buffered writes again on the new connection; fault N7 forgets the lost answer; fault W7 keeps the list it read.
  action reconnectAt(r: str, late: int): bool =
    val me = nodes.get(r)
    all {
      not(me.paused), not(alive(me)),
      nodes' = nodes.set(r, {
        ...me, conn: me.conn + 1, end: env.now + LIFE, late: late, up: true, idRead: false,
        lk: FAULT == "new-conn-keeps-list" and me.lk,
        pend:
          if (FAULT == "client-resend") me.pend
          else SESSIONS.mapBy(s =>
            if ((me.pend.get(s).st == "out" or me.pend.get(s).st == "lost") and FAULT != "resend-only") { ...me.pend.get(s), st: "lost" } else IDLE),
      }),
      wire' = if (FAULT == "client-resend") wire else wire.filter(w => not(w.rep == r and w.stage == "client")),
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
    }
  action reconnect(r: str): bool = reconnectAt(r, 0)

  // A session's key after its entry at number n (design line 115): the number comes from that entry, and the mark
  // from the newest entry at or below it that names a log number (a copy, or a gap entry with a number), among those
  // that stand and can be read. A gap entry that names no log number (the missing-row gap) is no floor; where no
  // entry below it names one, the mark stays. The tail read, the follower, rule B, the missing-row gap and the
  // refusal (`check`) all take the mark so. Fault "gap-hides-copy" takes the mark from the entry at n alone.
  def markAt(k: Key, s: str, n: int): Key =
    val c = copyAt(n)
    val named = copiesOf(s).filter(d => d.at <= n and d.at >= mbox.first and not(hidden(d)) and cLog(d) > 0)
    val d = copyAt(maxOf(named.map(x => x.at)))
    if (FAULT == "gap-hides-copy" or not(c.gapTo > 0 and c.gapLog == 0)) markKey(k, n, c.gapTo > 0, cLog(c), cSeq(c))
    else if (named == Set()) { ...k, num: n }
    else markKey(k, n, d.gapTo > 0, cLog(d), cSeq(d))
  // Reading the headers of the mailbox stream above `from`: each number and each message mark below what is found is
  // raised. `read` false leaves the numbers as they are; `mark` false raises the number alone.
  def headerRaise(ks: str -> Key, from: int, read: bool, mark: bool): str -> Key =
    SESSIONS.mapBy(s =>
      val cs = copiesOf(s).filter(c => c.at > from and not(hidden(c)))
      if (cs == Set() or not(read)) ks.get(s)
      else
        val c = copyAt(maxOf(cs.map(x => x.at)))
        if (c.at <= ks.get(s).num) ks.get(s)
        else if (not(mark)) { ...ks.get(s), num: c.at }
        else markAt(ks.get(s), s, c.at))

  // The slice's place as a new owner starts from it: under another log identity, no higher than the restored log.
  def placeStart: int = if (bkt.plog == log.id) bkt.pseq else min2(bkt.pseq, log.high)

  // A new owner, or an owner that goes back to a restored mailbox: it reads the bucket and reads the mailbox from m + 1
  // (01287e32, steps 2 and 5). Fault N1 leaves the tail read out, and rule B (`ownerRule`) too, which reads the same
  // newest copy at the new owner's first handle of each session and alone covers what the tail read finds; fault N6
  // keeps no message mark.
  def tailRaise(ks: str -> Key, from: int): str -> Key =
    headerRaise(ks, from, FAULT != "no-tail-read", FAULT != "tail-no-mark")

  // A slice with no place (its bucket came back empty, or under fault R1G it never started) reads the log's last
  // number, then looks for any session's record in the log under its present identity (INFRA-8632 6cf0a935): with
  // none it is the first start, at the last number; with one the place was lost, and it begins just below the log's
  // first number, skipping for each session what its mailbox holds by the tail read, from m = 0 (each session's newest
  // copy's source number, or the last number that its newest gap entry tells). Fault R1J always takes the last number.
  def lostPlace: bool = FAULT != "no-place-last" and log.first.to(log.last).exists(q => ent(q).kind == "list")
  def startAt: int = if (bkt.plog != 0) placeStart else if (lostPlace) log.first - 1 else log.last

  // The one look (draft v118, INFRA-8632 09273a43) for a session at place n: the newest record of the session at or
  // below n that the log holds counts. With none, only the session's oldest record above n decides, a repeat as if it
  // stood at the number of its first writing: first written at or below n, its list counts from n on (after a gap of
  // the log the session gets that gap); first written above n and resting on none, the session is new there and is
  // owed nothing before it; first written above n and resting on another record, the session gets one gap entry up to
  // the number before it and goes on from there. The result: the list, and the last number of that gap entry (0:
  // none). Fault R2M counts a repeat at its own number; so does fault L1, since this rule alone covers the older list
  // that L1 drops.
  def listRule(s: str, n: int): (Entry, int) =
    val at = listNum(s, n + 1)
    val above = (n + 1).to(log.last).filter(q => q >= log.first and ent(q).kind == "list" and ent(q).sess == s)
    val e = above.fold(log.last + 1, (a, q) => min2(a, q))
    val f = if (FAULT == "repeat-own-number" or FAULT == "list-not-kept") e else ent(e).fw
    if (at > 0) (ent(at), 0)
    else if (above == Set()) (NOLIST, 0)
    else if (f <= n) (ent(e), 0)
    else if (ent(e).ro == 0) (NOLIST, 0)
    else (ent(e), e - 1)

  // R2 (1) of spec v108 (calls v99, design line 206), for a session whose row names no list entry (absent or never
  // written; it reads as ZERO) and whose list is not new. The entry that decides is the session's newest list at or
  // below the place, which the Envoy-List-Before of the first list above the place names: Envoy writes the row at
  // each list that it passes, so its first write stands there, while the model's owner may pass more lists before its
  // first write of the row. Entries that ended by age still count. The row was lost where that entry lies at or after
  // `began`, or where `began` names another log identity or none (not known). Where no such entry exists, the row was
  // lost only where `began` names another log identity or none: under the log's present identity nothing was passed
  // under this bucket, and the first row takes the mailbox's newest number. A session with no list needs no row. The
  // numbers in rests_on and first_seq never decide; fault began-by-rests-on decides by the entry that the deciding one
  // rests on. `pl` and `began`: the place and `began` as the owner read them at its takeover.
  def rowLost(me: Rep, s: str, pl: int, began: (int, int)): bool =
    val q = newestBefore(s, pl + 1)
    val d = if (FAULT == "began-by-rests-on" and q > 0 and ent(q).ro > 0) ent(q).ro else q
    val otherBegan = began._1 != log.id
    if (q > 0) otherBegan or d >= began._2 else me.lst.get(s) != NOLIST and otherBegan
  // A list is new for a session without a row, which gets its first row without a gap: it carries neither
  // Envoy-List-Write-Before, first_seq nor first_write (`fwr`; its first writing is its own number), rests on none, and
  // the owner stands at it; and the mailbox holds nothing of the session. Fault written-back-as-new takes a list that
  // the read service wrote back as new.
  def isFirstList(e: Entry): bool = e.ro == 0 and 1 <= e.fw and e.fw <= log.last and log.ents.get(e.fw).uid == e.uid
  def isNew(s: str, e: Entry, p: int): bool =
    isFirstList(e) and p <= e.fw + 1 and (not(e.fwr) or FAULT == "written-back-as-new") and natsLast(s) == 0
  // An owner's start runs the one look at its place, or just below the log's first number where the place lies lower
  // (`handle` runs it there again with the log's gap). Fault R2F runs the look only after a gap: the start takes the
  // newest list before its place. The owner reads the place and the rows once, here, and its rule at each first write
  // decides from that read (`readE`, `readPlace`, `readBegan`), with `began` as its takeover writes it where the slice
  // had no place.
  def owning(me: Rep, rev: int, follow: bool): Rep =
    val start = startAt
    val rule = SESSIONS.mapBy(s => listRule(s, max2(start, log.first - 1)))
    val ks = tailRaise(bkt.keys, bkt.m)
    val lsts = SESSIONS.mapBy(s => if (FAULT == "rule-at-gap-only") listAt(s, start + 1) else rule.get(s)._1)
    {
      ...me, role: "owner", rev: rev, knownLog: log.id, knownMbox: mbox.id,
      sc: SESSIONS.mapBy(s => start + 1),
      lst: lsts,
      gto: SESSIONS.mapBy(s => if (FAULT == "rule-at-gap-only") 0 else rule.get(s)._2),
      key: ks, krev: bkt.krev,
      pend: SESSIONS.mapBy(s => IDLE),
      dirty: SESSIONS.filter(s => ks.get(s).num != bkt.keys.get(s).num),
      rowNum: SESSIONS.mapBy(s => bkt.keys.get(s).num),
      mseen: max2(bkt.m, if (FAULT == "no-tail-read") bkt.m else mbox.last),
      fpos: mbox.last,
      funtil: if (follow) env.now + FOLLOW else -1,
      cmp: SESSIONS,
      owe: Set(),
      readE: SESSIONS.mapBy(s => bkt.keys.get(s).e),
      readPlace: start,
      readBegan: if (bkt.plog == 0) (log.id, start) else bkt.began,
    }

  // Point 3 and 01287e32: on each new connection the replica reads both identities and the owner key. An owner whose
  // mailbox identity changed goes back to the restored keys; one whose log identity changed goes on from the highest
  // restored sequence, and takes each session's list there by the takeover's one look (`listRule`): a list written
  // again counts from its first writing, as a list of the earlier log counts through its ancestry (design line 171).
  // Fault 5 goes on from what it knew before the restore of the mailbox.
  action readIds(r: str): bool =
    val me = nodes.get(r)
    val seen = { ...me, idRead: true, knownLog: log.id, knownMbox: mbox.id }
    val stillOwner = me.role == "owner" and bkt.owner == r and bkt.rev == me.rev
    val mboxChanged = mbox.id != me.knownMbox and FAULT != "restore-keeps-memory"
    val logChanged = log.id != me.knownLog
    val nxt =
      if (me.role == "owner" and not(stillOwner)) { ...seen, role: "standby" }
      else if (not(stillOwner)) seen
      else if (mboxChanged) owning(seen, me.rev, false)
      else if (logChanged) {
        ...seen,
        sc: SESSIONS.mapBy(s => min2(me.sc.get(s), log.high + 1)),
        lst: SESSIONS.mapBy(s => listRule(s, min2(me.sc.get(s), log.high + 1) - 1)._1),
        gto: SESSIONS.mapBy(s => listRule(s, min2(me.sc.get(s), log.high + 1) - 1)._2),
      }
      else seen
    all { not(me.paused), alive(me), not(me.idRead), setNode(r, nxt) }

  // Point 12: each running program reads envoy_private_projects again; a new connection reads it first.
  action readList(r: str, stale: bool): bool =
    val me = nodes.get(r)
    all { not(me.paused), alive(me), setNode(r, { ...me, lk: true, lpriv: listRead(stale), lat: env.now }) }

  // The takeover's look (draft v96 point 2; the age table of INFRA-8632 3d801431): the new owner reads the log once,
  // at the highest number h of m's record and of the copies of the tail read (above m), each with the stored time
  // that it names. A sign: h above the log's last number; at h a message with another stored time; or h below the
  // log's first number and the message less than 71 hours old. No sign once it is 71 hours old or older. (The log
  // keeps first..last without a hole, so the row "none, not below the first number" does not arise.) A gap entry names
  // no log number, so the look passes over it. The look, the comparison of two copies and the slice's place count only
  // numbers of the log's present identity (row 2 of INFRA-8632 81d4fa47). Fault LE1 leaves the look out; fault LE3
  // signs at every h below the first number, without the time; fault LI1 counts numbers of an earlier identity too.
  def present(l: int): bool = l == log.id or FAULT == "old-identity-counts"
  def endLost(cs: Set[Copy], rec: MRec): bool =
    val named = cs.filter(c => c.seq > 0 and present(c.logId)).map(c => (c.seq, stime(c)))
      .union(if (present(rec.logId) and rec.seq > 0) Set((rec.seq, rec.t)) else Set())
    val h = maxOf(named.map(x => x._1))
    val atH = named.filter(x => x._1 == h).map(x => x._2)
    FAULT != "no-end-look" and named != Set() and (
      h > log.last
      or (h >= log.first and atH.exists(t => t != utime(ent(h).uid)))
      or (h < log.first and (FAULT == "age-without-time" or atH.exists(t => timed and env.now < t / SUB + AGE71))))

  // A standby takes the slice by a write conditional on the owner key, at any time (the lease is not modelled); where
  // the bucket holds no owner key (it came back empty, or under fault R1G no slice has started) that write is the
  // slice's start, outside the takeover budget. A slice with no place writes the one that it starts from: at the
  // first start, with its time and the word that nothing was left to read; where the place was lost, with an alert.
  // A session that has a key (its first list was taken in) but no record in the log at or above the place gets a gap
  // (the draft, "What happens at a loss": "A slice finds no list that counted at its place"); a session with a record
  // above the place is the list rule's case. Fault T5 tells no gap.
  action takeover(r: str): bool =
    val me = nodes.get(r)
    val start = startAt
    val noPlace = bkt.plog == 0
    val noList = SESSIONS.filter(s => listAt(s, start + 1) == NOLIST
      and not((start + 1).to(log.last).exists(q => q >= log.first and ent(q).kind == "list" and ent(q).sess == s))
      and 1.to(start).exists(q => q <= log.last and ent(q).kind == "list" and ent(q).sess == s))
    val tailRead = if (FAULT == "no-tail-read") Set() else mbox.copies.filter(c => c.at > bkt.m and not(hidden(c)))
    val sign = endLost(tailRead, bkt.hi)
    all {
      allowed("takeover") or bkt.owner == "", me.role != "owner", active(me),
      bkt' = {
        ...bkt, rev: bkt.rev + 1, owner: r, sign: sign,
        plog: if (noPlace) log.id else bkt.plog, pseq: if (noPlace) start else bkt.pseq,
        pw: if (noPlace) (if (lostPlace) -1 else env.now) else bkt.pw, began: if (noPlace) (log.id, start) else bkt.began,
      },
      nodes' = nodes.set(r, owning(me, bkt.rev + 1, true)),
      ghost' = {
        ...ghost, takeoverAt: env.now,
        gaps: if (FAULT == "no-gap") ghost.gaps else ghost.gaps.union(noList.map(s => (s, log.id, start + 1))),
        lookFrom: if (ghost.cut != Set() and bkt.plog == log.id) start else ghost.lookFrom,
        signLog: if (sign) log.id else ghost.signLog,
        alerts: if (noPlace and lostPlace) ghost.alerts + 1 else ghost.alerts,
        pwt: if (noPlace) (if (lostPlace) -1 else env.now) else ghost.pwt,
      },
      env' = if (bkt.owner == "") env else spend("takeover"),
      log' = log, mbox' = mbox, wire' = wire, keepRest,
    }

  // The tail follower: after a takeover it reads each copy stored up to its end, and raises numbers and marks.
  action followTail(r: str): bool =
    val me = nodes.get(r)
    val seen = mbox.copies.filter(c => c.at > me.fpos and c.st <= me.funtil and not(hidden(c)))
    val ks = SESSIONS.mapBy(s =>
      val cs = seen.filter(c => c.sess == s)
      if (cs == Set()) me.key.get(s)
      else
        val c = copyAt(maxOf(cs.map(x => x.at)))
        if (c.at <= me.key.get(s).num) me.key.get(s) else markAt(me.key.get(s), s, c.at))
    all {
      not(me.paused), me.role == "owner", seen != Set(),
      setNode(r, {
        ...me, key: ks, fpos: maxOf(seen.map(c => c.at)), mseen: max2(me.mseen, maxOf(seen.map(c => c.at))),
        dirty: me.dirty.union(SESSIONS.filter(s => ks.get(s) != me.key.get(s))),
      }),
    }

  def followerDone(me: Rep): bool =
    env.now > me.funtil and not(mbox.copies.exists(c => c.at > me.fpos and c.st <= me.funtil and not(hidden(c))))

  def judgeable(me: Rep, t: str): bool = t != "A" or fresh(me.lk, me.lat)
  def skipped(me: Rep, s: str, q: int): bool = me.key.get(s).mlog == log.id and q <= me.key.get(s).mseq
  def wants(me: Rep, s: str, q: int): bool =
    q <= log.last and q >= log.first and ent(q).kind == "msg" and not(skipped(me, s, q))
      and me.lst.get(s).topics.contains(ent(q).topic) and judgeable(me, ent(q).topic)
      and visibleTo(ent(q).topic, me.lst.get(s).sees, me.lpriv)
  def itemAt(q: int): Item = { logId: log.id, seq: q, uid: ent(q).uid, gapLog: 0, gapFrom: 0, gapTo: 0, topic: ent(q).topic }

  // The owner handles the entry at session s's place: one copy, or a batch of two (point 3), for one session at a
  // time; sessions in any interleaving. It holds a copy of topic A while its list is unknown. It stops at a message
  // that it cannot read, until it can (the draft, "A hole in the log": fan-out stops there); fault E1 passes it.
  // A place below the log's first number in the profiles where the log removes messages by their time means that
  // messages ended by age before the slice read them, or that the log lost its start (draft v96 point 2); under
  // `expire` it means that the stored place has passed them. First the slice looks for the sign (`placeYoung`). Only
  // without it does the first number tell a gap. Before the gap's entries are written, the one look (`listRule`) runs
  // for each session that the owner knows no list of (draft v118): the gap of the log goes to each session that it knew
  // and each that the look finds with a list first written at or below the end of the gap, whose list then counts
  // from the first number on; where the look owes a session a gap up to its oldest record, one entry names the higher
  // number. A session whose row has reached the gap's last number gets none. The entry is written like a copy on its
  // condition; the place passes those numbers once it is answered. A gap that the look owed at the owner's start
  // (`gto`) is written the same way. Fault R2L runs the look only at a start; fault R2N gives the gap only to the
  // sessions that the owner knew before the look. Fault GA1 lets the entry name that number as a copy names its
  // message; GA2 moves the place when the entry is sent; GA3 writes the entry also where the row has reached the
  // number; GA5 lets the first number alone decide.
  // The sign, from the slice's stored place q: the time of the place's last write, when that write said that nothing
  // was left to read, under 71 hours old, with the log's first number more than one above q: whatever stood between
  // was stored after that write and has not ended by age (draft v105). Or the look's table at the message at q (row 6
  // of INFRA-8632 81d4fa47): below the first number and less than 71 hours old, by its stored time, which `ents` keeps
  // after age. A place under an earlier log identity counts for nothing (row 2). Fault R1F has only the table.
  def placeYoung: bool =
    val q = bkt.pseq
    val fromWrite = FAULT != "start-without-time" and bkt.pw >= 0 and log.first > q + 1 and env.now < bkt.pw + AGE71
    val fromTable = 0 < q and q < log.first and env.now < utime(ent(q).uid) / SUB + AGE71
    timed and present(bkt.plog) and (fromWrite or fromTable)
  // The same sign as it stands, whatever a fault lets the slice see of it: the place write's time as it happened.
  def trueYoung: bool =
    val q = bkt.pseq
    timed and bkt.plog == log.id and (
      (ghost.pwt >= 0 and log.first > q + 1 and env.now < ghost.pwt + AGE71)
      or (0 < q and q < log.first and env.now < utime(ent(q).uid) / SUB + AGE71))
  action handle(r: str, s: str, batch: bool): bool =
    val me0 = nodes.get(r)
    val me = compared(me0, s)
    val p = me.sc.get(s)
    val e = ent(p)
    val k0 = me.key.get(s)
    val atZero = FAULT == "first-list-starts-at-zero" and bkt.keys.get(s) == ZERO and isFirstList(e)
    val below = p < log.first
    val known = me.lst.get(s) != NOLIST
    val look = below and not(known) and FAULT != "look-only-at-start"
    val rule = listRule(s, log.first - 1)
    val owed = not(below) and p <= me.gto.get(s)
    val gapTo = if (look) max2(log.first - 1, rule._2) else if (below) log.first - 1 else me.gto.get(s)
    val found = look and rule._1 != NOLIST and FAULT != "gap-known-only"
    val placeSign = timed and below and placeYoung and FAULT != "first-number-decides"
    val gap = ((timed and below and (known or found)) or owed)
      and (FAULT == "gap-all-again" or not(k0.mlog == log.id and k0.mseq >= gapTo))
    val named = FAULT == "gap-names-message"
    val gi = {
      logId: if (named) log.id else 0, seq: if (named) gapTo else 0, uid: 0,
      gapLog: log.id, gapFrom: if (k0.mlog == log.id) max2(p, k0.mseq + 1) else p, gapTo: gapTo, topic: "",
    }
    val two = not(gap) and MODE == "batch" and batch and wants(me, s, p + 1) and not(env.bad.contains(p + 1))
    val items = if (gap) [gi] else if (two) [itemAt(p), itemAt(p + 1)] else [itemAt(p)]
    val w = {
      wid: env.wid + 1, rep: r, conn: me.conn, sess: s, items: items,
      gen: if (gap and not(known)) rule._1.gen else me.lst.get(s).gen,
      cond: k0.num, prev: k0.num, sentAt: -1, stage: "client",
    }
    val pd = {
      st: "out", wid: env.wid + 1, items: items, cond: w.cond, prev: w.prev, gen: w.gen, cend: me.end, named: 0,
      since: -1, mfl: me.mseen,
    }
    all {
      active(me), me.role == "owner", me.pend.get(s).st == "idle", p <= log.last,
      not(me.owe.contains(s)),
      not(env.bad.contains(p)) or FAULT == "pass-unreadable",
      below or owed or env.bad.contains(p) or e.kind != "msg" or skipped(me, s, p)
        or not(me.lst.get(s).topics.contains(e.topic)) or judgeable(me, e.topic),
      if (placeSign) all {
        bkt' = { ...bkt, sign: true }, ghost' = { ...ghost, signLog: log.id },
        env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
      }
      else if (gap) all {
        nodes' = nodes.set(r, {
          ...me, pend: me.pend.set(s, pd), sc: if (FAULT == "gap-place-first") me.sc.set(s, gapTo + 1) else me.sc,
          lst: if (look) me.lst.set(s, rule._1) else me.lst,
        }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, keepRest,
        ghost' = if (below and trueYoung) { ...ghost, young: ghost.young.union(Set((s, log.id))) } else ghost,
      }
      else if (below) setNode(r, { ...me0, lst: if (look) me0.lst.set(s, rule._1) else me0.lst, sc: me0.sc.set(s, log.first) })
      else if (env.bad.contains(p)) setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })
      // Passing an entry of the session's list renews the row, which then names it; the place waits for that write.
      // Fault first-list-starts-at-zero: at a never-renewed first list of a session without a row, the row's number
      // starts at 0, with no read of the mailbox (rule B is not applied); the message mark stays.
      else if (e.kind == "list" and e.sess == s)
        val renewed = {
          ...me0, lst: me0.lst.set(s, e), sc: me0.sc.set(s, p + 1), dirty: me0.dirty.union(Set(s)),
          key: me0.key.set(s, { ...me0.key.get(s), num: if (atZero) 0 else me0.key.get(s).num, e: e.uid }),
        }
        setNode(r, if (atZero) leaveCmp(renewed, s) else renewed)
      else if (e.kind == "list" or not(me0.lst.get(s).topics.contains(e.topic))
        or (FAULT == "copied-judged-before-b" and skipped(me0, s, p)))
        setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })
      else if (not(visibleTo(e.topic, me0.lst.get(s).sees, me0.lpriv))) setNode(r, { ...me0, sc: me0.sc.set(s, p + 1) })
      // A message is judged copied by the key after rule B: where B raised the number and mark over it, the owner passes
      // it, the raised key stands and the row follows it, and B counts as used. Fault copied-judged-before-b judges by
      // the key before B and copies the message again.
      else if (FAULT != "copied-judged-before-b" and skipped(me, s, p)) setNode(r, { ...me, sc: me.sc.set(s, p + 1) })
      else all {
        nodes' = nodes.set(r, { ...me, pend: me.pend.set(s, pd) }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
      },
    }

  // The client sends a write to a hub server on the connection on which it was judged, up to the closing connection's
  // last writes. Fault W6: on the next one too.
  action push(w: Write): bool =
    val me = nodes.get(w.rep)
    all {
      w.stage == "client", not(me.paused), canSend(me), w.conn == me.conn or FAULT == "client-resend",
      wire' = wire.exclude(Set(w)).union(Set({ ...w, conn: me.conn, stage: "hub", sentAt: env.now })),
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, ghost' = ghost, keepRest,
    }

  // Point 3 asks for the write again: the owner sends it on the same connection, unless its message mark has passed
  // the write's last message meanwhile (the follower found the copy), which counts the write as stored. Fault N7 also
  // sends it again when no answer came, with nothing read first.
  action resend(r: str, s: str): bool =
    val me = nodes.get(r)
    val pd = me.pend.get(s)
    val lastIt = pd.items[pd.items.length() - 1]
    val covered = me.key.get(s).mlog == itLog(lastIt) and me.key.get(s).mseq >= itSeq(lastIt)
    val w = {
      wid: env.wid + 1, rep: r, conn: me.conn, sess: s, gen: pd.gen, items: pd.items, cond: pd.cond, prev: pd.prev,
      sentAt: -1, stage: "client",
    }
    all {
      active(me), me.role == "owner",
      pd.st == "retry" or (FAULT == "resend-only" and pd.st == "out" and not(wire.exists(x => x.wid == pd.wid))),
      if (covered and pd.st == "retry")
        setNode(r, { ...me, pend: me.pend.set(s, IDLE), sc: if (itLog(lastIt) == log.id) me.sc.set(s, itSeq(lastIt) + 1) else me.sc })
      else all {
        nodes' = nodes.set(r, { ...me, pend: me.pend.set(s, { ...pd, st: "out", wid: env.wid + 1, cend: me.end }) }),
        wire' = wire.union(Set(w)),
        env' = { ...env, wid: env.wid + 1 },
        log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
      },
    }

  // A lost answer is resolved before the owner goes on: it reads the headers of the mailbox stream from what it has
  // seen up to the stream's last sequence, read now, and raises each number and mark. Its write counts as stored if
  // the session's newest copy is from that message or a later one of the same log; else it is sent again on the same
  // connection, or, after a new connection, judged again from the session's place. Its follower then keeps reading
  // the stream until the connection that carried the write has ended and the 480 s margin has passed, so a write that
  // a hub server held still raises the number. Fault N9 stops at the header read.
  action resolve(r: str, s: str): bool =
    val me = nodes.get(r)
    val pd = me.pend.get(s)
    val ks = headerRaise(me.key, me.mseen, true, true)
    val lastItem = pd.items[pd.items.length() - 1]
    val done = ks.get(s).mlog == itLog(lastItem) and ks.get(s).mseq >= itSeq(lastItem)
    val follow = FAULT != "follower-stops-at-read" and pd.cend + MARGIN > me.funtil
    all {
      FAULT != "resend-only", active(me), me.role == "owner",
      pd.st == "lost" or (pd.st == "out" and not(wire.exists(x => x.wid == pd.wid and x.stage == "client"))),
      setNode(r, {
        ...me, key: ks, mseen: max2(me.mseen, mbox.last),
        dirty: me.dirty.union(SESSIONS.filter(x => ks.get(x) != me.key.get(x))),
        sc: if (done and itLog(lastItem) == log.id) me.sc.set(s, itSeq(lastItem) + 1) else me.sc,
        pend: me.pend.set(s,
          if (done or pd.st == "lost") IDLE
          else { ...pd, st: "retry", cond: ks.get(s).num, prev: ks.get(s).num }),
        fpos: if (follow) max2(me.fpos, mbox.last) else me.fpos,
        funtil: if (follow) pd.cend + MARGIN else me.funtil,
      }),
    }

  // m's record as m moves to n (draft v96 point 2), from the record and the copies above the stored m up to n, which
  // the owner knows by m's three bounds. A record under an earlier log identity counts for nothing, and only copies
  // under the present one count (fault LI1 counts the others too). Fault LE2 keeps the record as it was; fault LE4
  // takes the newest copy at the highest number, also where the record names that number with another stored time.
  def passed(n: int): Set[Copy] = mbox.copies.filter(c => c.at > bkt.m and c.at <= n and c.seq > 0 and present(c.logId))
  def recBase: MRec = if (present(bkt.hi.logId)) bkt.hi else NOREC
  def hiAfter(n: int): MRec =
    val cs = passed(n)
    val h = maxOf(cs.map(c => c.seq))
    val newest = copyAt(maxOf(cs.filter(c => c.seq == h).map(c => c.at)))
    if (FAULT == "end-mark-stale") bkt.hi
    else if (cs == Set() or h < recBase.seq or (h == recBase.seq and FAULT != "end-mark-keeps-one")) recBase
    else { logId: log.id, seq: h, t: stime(newest) }
  // At a write of m (INFRA-8632 3d801431, point 2): a copy that m would pass and that names the record's number with
  // another stored time, or two such copies with one number and two stored times, raise the sign at once, and m does
  // not move. Fault LE4 leaves this out.
  def twoIds(n: int): bool =
    val cs = passed(n)
    FAULT != "end-mark-keeps-one" and cs.exists(c =>
      (recBase.seq > 0 and c.seq == recBase.seq and stime(c) != recBase.t)
        or cs.exists(d => d.seq == c.seq and stime(d) != stime(c)))
  // The owner notes that sign instead of its write.
  action signAtM: bool = all { bkt' = { ...bkt, sign: true }, nodes' = nodes, ghost' = { ...ghost, signLog: log.id } }

  // The time that a write of place `pos` records with the word that nothing was left to read: now, where the place is
  // the log's last number; else none (draft v105). Fault R1H keeps only the first start's time, while the place
  // stays where that start put it.
  def placeWord(pos: int): int =
    if (FAULT == "time-at-first-start") (if (pos == bkt.pseq and bkt.plog == log.id) bkt.pw else -1)
    else if (pos == log.last) env.now else -1

  // 01287e32: the owner writes the keys of the sessions it touched and the slice's key in one batch, conditional on
  // the owner key. On a refusal it reads the owner key and stops if another holds it.
  action writeKeys(r: str): bool =
    val me = nodes.get(r)
    val pos = SESSIONS.fold(log.last + 1, (m, s) => min2(m, me.sc.get(s))) - 1
    all {
      MODE == "batch", active(me), me.role == "owner",
      me.dirty != Set() or pos != bkt.pseq or me.mseen != bkt.m,
      if (bkt.rev != me.rev and FAULT != "keys-without-owner-key") all { refusedOnOwner(r, me), ghost' = ghost }
      else if (twoIds(me.mseen)) signAtM
      else all {
        bkt' = {
          ...bkt, keys: SESSIONS.mapBy(s => if (me.dirty.contains(s)) me.key.get(s) else bkt.keys.get(s)), m: me.mseen,
          hi: hiAfter(me.mseen), plog: log.id, pseq: pos, pw: placeWord(pos), gone: bkt.gone.exclude(me.dirty),
        },
        nodes' = nodes.set(r, { ...me, dirty: Set(), rowNum: SESSIONS.mapBy(s => if (me.dirty.contains(s)) me.key.get(s).num else me.rowNum.get(s)) }),
        ghost' = {
          ...ghost, pwt: if (pos == log.last) env.now else -1,
          rowsHeld: if (allowed("rowBack")) SESSIONS.mapBy(s =>
            if (me.dirty.contains(s)) ghost.rowsHeld.get(s).union(Set(me.key.get(s))) else ghost.rowsHeld.get(s))
            else ghost.rowsHeld,
        },
      },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }
  // A write refused on the owner key: the writer reads the owner key and stops if another holds it.
  action refusedOnOwner(r: str, me: Rep): bool = all {
    bkt' = bkt,
    nodes' = nodes.set(r, if (bkt.owner != r) { ...me, role: "standby", pend: SESSIONS.mapBy(s => IDLE) } else me),
  }

  // The modes "single" and "single-own": one session's row. On the owner condition ("single"), a refusal ends as for
  // the batch. On its own key's revision ("single-own"), a refusal reads that key at the leader (C30's rule A): where
  // the slice is no longer its own (another owner, or the bucket came back with none), the replica stops as on the
  // owner condition, with no gap and no row. Else the owner keeps the higher number of the two and never takes an
  // older stored value; from a higher stored number it takes the number and the mark alone, and its own list entry
  // stays. The row stays to be written while the stored one is behind the kept one in its number or its list entry,
  // and the owner then writes its whole row again on the revision that it read: a row that went back or vanished
  // after the takeover's read is so restored, and nothing is told. (A higher stored number with an older list entry
  // needs a session that is behind, whose row names a newer list while a message before it is still owed; module wayA
  // has no such session, so this module cannot reach that order.) A running owner writes no missing-row gap
  // there (design line 395, calls v99: "One owner writes none"); only a new owner's rule (`ownerRule`) owes it, before
  // its first write. A new owner applies that rule first, without rule B under faults "renew-without-compare" and
  // N1. Fault
  // SW2 writes with no condition; fault "adopt-older-row" takes the stored value after a refusal; fault
  // "running-owner-tells" owes the missing-row gap after a refusal that finds the row gone, by the bucket as it is
  // then; fault "refusal-clears-by-number" stops writing once the stored number has reached its own, whatever list
  // entry the stored row names.
  action writeRow(r: str, s: str): bool =
    val me = ownerRule(nodes.get(r), s, FAULT != "renew-without-compare" and FAULT != "no-tail-read")
    val own = MODE == "single-own"
    val ok = FAULT == "row-no-condition" or (if (own) bkt.krev.get(s) == me.krev.get(s) else bkt.rev == me.rev)
    val k = bkt.keys.get(s)
    val nrev = bkt.krev.get(s) + 1
    val adopt = FAULT == "adopt-older-row"
    val kept = if (adopt) k else if (k.num > me.key.get(s).num) { ...k, e: me.key.get(s).e } else me.key.get(s)
    val current = if (FAULT == "refusal-clears-by-number") k.num >= me.key.get(s).num
      else k.num >= kept.num and k.e == kept.e
    all {
      MODE != "batch", active(me), me.role == "owner", me.dirty.contains(s), not(me.owe.contains(s)),
      if (ok) all {
        bkt' = {
          ...bkt, keys: bkt.keys.set(s, me.key.get(s)), krev: if (own) bkt.krev.set(s, nrev) else bkt.krev,
          gone: bkt.gone.exclude(Set(s)),
        },
        nodes' = nodes.set(r, {
          ...me, dirty: me.dirty.exclude(Set(s)), krev: if (own) me.krev.set(s, nrev) else me.krev,
          rowNum: me.rowNum.set(s, me.key.get(s).num),
        }),
      } else if (own and bkt.owner == r) all {
        bkt' = bkt,
        nodes' = nodes.set(r, {
          ...me, key: me.key.set(s, kept), krev: me.krev.set(s, bkt.krev.get(s)), rowNum: me.rowNum.set(s, k.num),
          dirty: if (current or adopt) me.dirty.exclude(Set(s)) else me.dirty,
          owe: if (FAULT == "running-owner-tells" and k.e == 0 and not(isNew(s, me.lst.get(s), me.sc.get(s)))
            and rowLost(me, s, placeStart, bkt.began)) me.owe.union(Set(s)) else me.owe,
        }),
      } else refusedOnOwner(r, me),
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
      ghost' = if (ok and allowed("rowBack"))
        { ...ghost, rowsHeld: ghost.rowsHeld.set(s, ghost.rowsHeld.get(s).union(Set(me.key.get(s)))) } else ghost,
    }
  // C30, a new owner's rule for each row, once, at its first write for the session, whatever causes it (a copy, a gap
  // entry, the row; INFRA-8632 e89cbac8, 93cfa204; spec v108 R2). It decides from the row, the place and `began` as
  // the owner read them at its takeover (`owning`), never from a later read of the bucket. A row that names no list
  // entry follows R2 (1): the session is owed the missing-row gap (`row_lost`) first where the row was lost
  // (`rowLost`) and its list is not new; fault "zero-row-no-gap" never owes it. A row that names an entry E follows R2
  // (2): where E is 71 hours old or more, a copy that the row does not know may have ended, so the gap comes first;
  // the test is E's age alone, and a change of log identity is none; fault "older-row-no-age-check" leaves it out.
  // Else nothing has ended that the row does not know, and the owner reads the session's newest number in the mailbox
  // and, where it is higher than its own, raises its number and mark to it, so the row follows (rule B; also the
  // rebuild of a missing row). `withB` false leaves out rule B.
  pure def leaveCmp(me: Rep, s: str): Rep =
    val rest = me.cmp.exclude(Set(s))
    {
      ...me, cmp: rest, readE: me.readE.set(s, 0), readPlace: if (rest == Set()) 0 else me.readPlace,
      readBegan: if (rest == Set()) (0, 0) else me.readBegan,
    }
  def ownerRule(me: Rep, s: str, withB: bool): Rep =
    val ev = me.readE.get(s)
    val lost =
      if (ev == 0) FAULT != "zero-row-no-gap" and not(isNew(s, me.lst.get(s), me.sc.get(s)))
        and rowLost(me, s, me.readPlace, me.readBegan)
      else FAULT != "older-row-no-age-check" and env.now >= utime(ev) / SUB + AGE71
    val n = natsLast(s)
    val c = readAt(n)
    if (not(me.cmp.contains(s))) me
    else if (lost) leaveCmp({ ...me, owe: me.owe.union(Set(s)) }, s)
    else if (withB and n > me.key.get(s).num and c != NOCOPY) leaveCmp({
      ...me, dirty: me.dirty.union(Set(s)), key: me.key.set(s, markAt(me.key.get(s), s, n)),
    }, s)
    else leaveCmp(me, s)
  def compared(me: Rep, s: str): Rep = ownerRule(me, s, FAULT != "no-tail-read")
  // C30's missing-row gap: where the session's row is gone, the owner first writes the session a gap entry on the
  // condition of the mailbox's newest copy, which the entry names as the copy before, before any copy and before the
  // row. A gap with no log number is no floor, and the copy below it supplies one (design line 630): so the owner
  // first raises its mark as rule B does (`markAt`; where no entry that names a log number stands, the mark stays).
  // The entry names no log identity, so the place does not move. The read of the newest number and the append are one
  // step here: a write between them would make the condition fail, and the owner would read again. Fault
  // "row-lost-keeps-mark" leaves the mark where it was.
  action missingRowGap(r: str, s: str): bool =
    val me = compared(nodes.get(r), s)
    val n = natsLast(s)
    val c = readAt(n)
    val k0 = me.key.get(s)
    val k = if (FAULT != "row-lost-keeps-mark" and n > k0.num and c != NOCOPY)
      markAt(k0, s, n) else k0
    val a = mbox.last + 1
    val g = { ...NOCOPY, at: a, sess: s, gen: ses.get(s).gen, prev: n, st: env.now, gapTo: 1 }
    all {
      active(me), me.role == "owner", me.owe.contains(s), me.pend.get(s).st == "idle",
      not(mbox.full), mbox.lead == mbox.last, not(indexLost(s)),
      mbox' = { ...mbox, last: a, copies: mbox.copies.union(Set(g)), lead: a },
      nodes' = nodes.set(r, {
        ...me, owe: me.owe.exclude(Set(s)), key: me.key.set(s, { ...k, num: a, e: me.lst.get(s).uid }),
        dirty: me.dirty.union(Set(s)), mseen: max2(me.mseen, a),
      }),
      env' = env, log' = log, bkt' = bkt, wire' = wire, ghost' = ghost, keepRest,
    }
  // torx#65 (NATS 2.15.1): a deposed leader answers "wrong last sequence" with no number to a write that the new
  // leader stores. A row so answered stands in the bucket under a new revision; the owner keeps it to be written, and
  // its next write, on the same revision, is refused and reads the row (`writeRow`). Only profile "tinyNoNum" has such
  // answers, at most two in a run. A place so answered is the model's stored place: the owner keeps no memory of a
  // place write, and its next one, on the same owner condition, holds.
  action rowLandsNoNumber(r: str, s: str): bool =
    val me = nodes.get(r)
    all {
      allowed("landNoNum"), MODE == "single-own", active(me), me.role == "owner", me.dirty.contains(s),
      bkt.krev.get(s) == me.krev.get(s),
      bkt' = { ...bkt, keys: bkt.keys.set(s, me.key.get(s)), krev: bkt.krev.set(s, bkt.krev.get(s) + 1), gone: bkt.gone.exclude(Set(s)) },
      env' = spend("landNoNum"),
      ghost' = if (allowed("rowBack"))
        { ...ghost, rowsHeld: ghost.rowsHeld.set(s, ghost.rowsHeld.get(s).union(Set(me.key.get(s)))) } else ghost,
      log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, keepRest,
    }
  // The slice's "right up to" m (draft v80, "the place up to which the numbers are right"; INFRA-8632 4d7383e2 and
  // aca4820c), on the owner condition: the last copy that the owner knows, and never above any of three bounds.
  // (a) Just below the lowest copy whose row is not stored yet: of the copies that the owner knows, those above the
  // session's row as it last wrote or read it. (b) For each write sent and not yet answered or settled, the highest
  // number that the owner knew when it sent it. (c) While its tail follower runs after a takeover, the number up to
  // which it has read. The owner never moves m back. Faults SW4, SW5 and SW6 each leave one bound out.
  def mPos(me: Rep): int =
    val a = if (FAULT == "m-before-row") NOEND else me.dirty.fold(NOEND, (acc, s) => mbox.copies.fold(acc, (x, c) =>
      if (c.sess == s and c.at > me.rowNum.get(s) and c.at <= me.key.get(s).num) min2(x, c.at - 1) else x))
    val b = if (FAULT == "m-past-unanswered") NOEND else SESSIONS.fold(NOEND, (acc, s) =>
      if (me.pend.get(s).st != "idle") min2(acc, me.pend.get(s).mfl) else acc)
    val c = if (FAULT == "m-past-tail-read" or followerDone(me)) NOEND else me.fpos
    min2(me.mseen, min2(a, min2(b, c)))
  action writeM(r: str): bool =
    val me = nodes.get(r)
    val pos = mPos(me)
    all {
      MODE != "batch", active(me), me.role == "owner", pos > bkt.m,
      if (bkt.rev != me.rev) all { refusedOnOwner(r, me), ghost' = ghost }
      else if (twoIds(pos)) signAtM
      else all { bkt' = { ...bkt, m: pos, hi: hiAfter(pos) }, nodes' = nodes, ghost' = ghost },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }
  // The slice's place, on the owner condition: the copy, then the session's row, then the place. A session whose row
  // is not stored yet keeps the place where it is. Fault SW1 moves the place as the batch did, past unstored rows;
  // fault SW3 writes it with no owner condition.
  def placePos(me: Rep): int = SESSIONS.fold(log.last + 1, (m, s) =>
    min2(m, if (me.dirty.contains(s) and FAULT != "place-before-row") placeStart + 1 else me.sc.get(s))) - 1
  action writePlace(r: str): bool =
    val me = nodes.get(r)
    val pos = placePos(me)
    all {
      MODE != "batch", active(me), me.role == "owner", pos != bkt.pseq or bkt.plog != log.id,
      if (bkt.rev == me.rev or FAULT == "place-no-owner") all {
        bkt' = { ...bkt, plog: log.id, pseq: pos, pw: placeWord(pos) }, nodes' = nodes,
        ghost' = { ...ghost, pwt: if (pos == log.last) env.now else -1 },
      }
      else all { refusedOnOwner(r, me), ghost' = ghost },
      env' = env, log' = log, mbox' = mbox, wire' = wire, keepRest,
    }
  // A session's end, in its smallest form: it deletes the session's row, a new revision of that key (INFRA-8632
  // 1403a1ce, draft v81). The owner stores the row all the same, since a successor may read the mailbox by its number;
  // on its own key's revision ("single-own") that write is refused once, reads the delete and writes on it. Module
  // wayA has no successor and nothing else that an end changes, and only scripted runs take this step.
  action sessionEnds(s: str): bool = all {
    bkt' = { ...bkt, keys: bkt.keys.set(s, ZERO), krev: bkt.krev.set(s, bkt.krev.get(s) + 1) },
    env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }

  // Point 11: after the wait from the closing's store time, the slice owner writes one empty message to the mailbox
  // stream; once NATS confirms it, P counts as private. A copy that a stream without quorum took is stored before it,
  // or never. A full stream refuses the empty message too, so P counts as private only once room returns. Fault W5
  // leaves the write out.
  action barrier(r: str): bool =
    val me = nodes.get(r)
    all {
      active(me), me.role == "owner", closed, not(priv.counted), env.now >= priv.closedAt + WAIT,
      FAULT == "no-barrier" or not(wire.exists(w => w.stage == "taken")),
      FAULT == "no-barrier" or not(mbox.full),
      mbox' = if (FAULT == "no-barrier") mbox else { ...mbox, last: mbox.last + 1, lead: mbox.last + 1 },
      priv' = { ...priv, counted: true },
      env' = env, log' = log, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rd' = rd, ses' = ses,
    }

  // ---------------- The mailbox stream ----------------

  // A stream that has lost its quorum takes a write and stores it later, or never.
  action take(w: Write): bool = all {
    allowed("noquorum"), w.stage == "hub",
    wire' = wire.exclude(Set(w)).union(Set({ ...w, stage: "taken" })),
    env' = spend("noquorum"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, ghost' = ghost, keepRest,
  }
  action dropTaken(w: Write): bool = all {
    w.stage == "taken",
    wire' = wire.exclude(Set(w)),
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, ghost' = ghost, keepRest,
  }

  pure def retried(me: Rep, s: str, items: List[Item], cond: int, prev: int, gen: int, k: Key): Rep =
    { ...me, key: me.key.set(s, k),
      pend: me.pend.set(s, { ...me.pend.get(s), st: "retry", wid: 0, items: items, cond: cond, prev: prev, gen: gen, named: 0, since: -1 }) }
  // Fault N4' takes 0 as the condition where the refusal named a number.
  pure def condFrom(l: int): int = if (FAULT == "zero-on-named") 0 else l

  // Point 3: a refusal names the number `last`; the owner reads a copy by its number before it decides (`check`).
  // Fault 3 counts the refusal as done.
  def onRefusal(me: Rep, w: Write, last: int): Rep =
    val s = w.sess
    if (FAULT == "refusal-done") { ...me, sc: me.sc.set(s, itSeq(w.items[w.items.length() - 1]) + 1), pend: me.pend.set(s, IDLE) }
    else { ...me, pend: me.pend.set(s, { ...me.pend.get(s), st: "check", named: last, since: -1 }) }

  // 01287e32, steps 3 and 4. At or above its own number the owner reads the copy that the refusal named; below it, it
  // reads its own newest copy, whose message it knows, at the leader. A copy that does not come is decided by its
  // number: below the mailbox's first sequence it ended by age; above the leader's last it is not there yet and is asked
  // again, and after a minute the store has lost confirmed writes; between the two it is damaged (20 tries, here one
  // read: nothing in the model brings a damaged copy back but a repair). Another session's copy, or a copy of another
  // message, at the owner's number means lost confirmed writes; the owner then appends nothing more for that session
  // (`loss`). Each other row ends in a retry: the copy is there already, a lag (its own number), or a copy that ended
  // or is damaged (the refusal's number, naming the copy before; an alert for damage below the writer's number).
  // Fault G1 takes a "not there" at or above the first copy at once for damage; fault N3 takes an empty mailbox for
  // damage and waits.
  action check(r: str, s: str): bool =
    val me = nodes.get(r)
    val pd = me.pend.get(s)
    val last = pd.named
    val k0 = me.key.get(s)
    val own = k0.num
    val n = pd.items.length()
    val lastItem = pd.items[n - 1]
    val upper = last > own or (last == own and last > 0)
    val x = if (upper) last else own
    val c = readAt(x)
    val gone = c == NOCOPY and x < mbox.first
    val notYet = c == NOCOPY and not(gone) and x > mbox.lead and FAULT != "not-there-as-damage"
    val damaged = c == NOCOPY and not(gone) and not(notYet)
    val ownGap = c.gapTo > 0 and c.gapLog == 0
    val foreign = c != NOCOPY and (c.sess != s or (not(upper) and not(ownGap) and (cLog(c) != k0.mlog or cSeq(c) != k0.mseq)))
    val lost = foreign or (notYet and mbox.lead == mbox.last and pd.since >= 0 and env.now >= pd.since + MIN)
    val k = markAt(k0, s, last)
    val same = FAULT == "no-log-id" or cLog(c) == itLog(lastItem)
    val emptyAsDamage = FAULT == "empty-as-damage" and not(upper) and last == 0
    val nxt =
      if (lost) { ...me, pend: me.pend.set(s, { ...pd, st: "loss" }) }
      else if (notYet) { ...me, pend: me.pend.set(s, { ...pd, since: if (pd.since < 0) env.now else pd.since }) }
      else if (upper)
        if (gone or damaged) retried(me, s, pd.items, condFrom(last), last, pd.gen, { ...k0, num: last })
        else if (same and cSeq(c) >= itSeq(lastItem))
          { ...me, key: me.key.set(s, k), sc: me.sc.set(s, itSeq(lastItem) + 1), pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)) }
        else if (n == 2 and same and cSeq(c) >= itSeq(pd.items[0])) retried(me, s, [lastItem], condFrom(last), last, pd.gen, k)
        else retried(me, s, pd.items, condFrom(last), last, pd.gen, k)
      else if (emptyAsDamage) retried(me, s, pd.items, pd.cond, pd.prev, pd.gen, k0)
      else if (gone or damaged) retried(me, s, pd.items, condFrom(last), own, pd.gen, k0)
      else retried(me, s, pd.items, own, own, pd.gen, k0)
    all {
      active(me), me.role == "owner", pd.st == "check", nxt != me,
      nodes' = nodes.set(r, nxt),
      ghost' =
        if (not(upper) and damaged and not(lost) and not(emptyAsDamage)) { ...ghost, alerts: ghost.alerts + 1 } else ghost,
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, wire' = wire, keepRest,
    }

  // A refusal with no number: a full stream refuses an append whose condition holds (`stream.go` checks the condition
  // before it stores), and the hub's build answers an error where the session's index cannot be loaded. The copy
  // waits in order, with the same condition, until room returns or the index is repaired; nothing is dropped. Fault F1
  // takes "full" as a refusal for good and passes the copy.
  def onNoNumber(me: Rep, w: Write, full: bool): Rep =
    val s = w.sess
    if (full and FAULT == "full-for-good") { ...me, sc: me.sc.set(s, itSeq(w.items[w.items.length() - 1]) + 1), pend: me.pend.set(s, IDLE) }
    else retried(me, s, w.items, w.cond, w.prev, w.gen, me.key.get(s))

  // The copies of one write, with consecutive numbers from base + 1: the first names `prev`, each later one "the one
  // directly before me" (fault N5: the copy before the batch).
  pure def copiesFrom(w: Write, items: List[Item], prev: int, base: int, now: int): Set[Copy] =
    items.indices().map(i => {
      at: base + 1 + i, sess: w.sess, gen: w.gen, logId: items[i].logId, seq: items[i].seq, uid: items[i].uid,
      prev: if (i == 0 or FAULT == "batch-names-before") prev else DIRECT, st: now,
      gapLog: items[i].gapLog, gapFrom: items[i].gapFrom, gapTo: items[i].gapTo, topic: items[i].topic,
    })
  // A copy of a message for s repeats one that s holds under the same log identity or a later one. A copy under a
  // later identity is none: after a restore of the log "some copies are stored twice, and the host's record hides the
  // second" (the parent, "What happens at a loss", row "The log").
  def isRepeat(s: str, it: Item): bool = copiesOf(s).exists(c => c.uid == it.uid and c.logId >= it.logId)
  // The ghost record of copies stored for session s under hash gen, in this order.
  def withCopies(g: Ghost, s: str, gen: int, items: List[Item]): Ghost =
    val its = items.select(it => it.gapTo == 0)
    val us = uids(items)
    val fs = g.firstSeen.get((s, mbox.id))
    val seeNot = not(ses.get(s).sees.contains("P"))
    {
      ...g,
      firstSeen: g.firstSeen.set((s, mbox.id), us.foldl(fs, (l, u) => if (has(l, u)) l else l.append(u))),
      repeats: g.repeats.union(its.indices().filter(i => isRepeat(s, its[i]) or us.indices().exists(j => j < i and us[j] == us[i]))
        .map(i => (s, mbox.id, us[i]))),
      lateStores: g.lateStores.union(us.indices().filter(i =>
        ses.get(s).gen == gen and g.topic.get(us[i]) == "A" and priv.counted and seeNot).map(i => (s, us[i]))),
    }
  // NATS pushes each stored copy once, live, to the session's live name `<sess>.<gen>`; a hub server holds the text
  // like any other (A2). A gap entry counts as no message and wakes nobody.
  def livePushes(w: Write, items: List[Item]): Set[Text] =
    items.indices().filter(i => items[i].gapTo == 0)
      .map(i => { sess: w.sess, uid: items[i].uid, sgen: w.gen, sentAt: env.now, src: "live", stage: "first" })
  pure def uids(items: List[Item]): List[int] = items.foldl([], (l, it) => if (it.gapTo > 0) l else l.append(it.uid))
  def batchInFlight: bool = wire.exists(x => x.stage == "rest")

  // The store answers a write: stored if the last copy on <sess>.* is the one it names, else refused with the number
  // NATS has. NATS pushes each stored copy once, live, to the connection that listens on its exact subject. A batch
  // is one entry: its copies take consecutive numbers. Its last copy carries the same condition as its first (version
  // 24), so the condition holds until the batch is stored. Fault N8 puts the condition on the first copy only: while
  // the batch is in flight, another write for the session is checked against the state after the batch's first copy,
  // and lands after the batch (INFRA-8632, 28449613). The answer comes when the write is done, and can be lost.
  // nats-server 2.15.4 can miss the condition header when an earlier header value spells its name twice (INFRA-8632,
  // 0d40fe4d): `missed` is that path, which only a copy that carries the sender's raw value (fault H1) can take.
  // A leader that lags refuses a condition that does not match its own view at once, naming its view; one that matches
  // is applied after the leader's backlog, against the whole stream. `noNum` (torx#65, profile "tinyNoNum"): the write
  // is stored, and its writer hears "refused, no number" from a deposed leader, so it tries again with the same
  // condition.
  action storeApply(w: Write, answered: bool, missed: bool, noNum: bool): bool =
    val s = w.sess
    val full = if (FAULT == "exact-subject") natsLastExact(s, w.gen) else natsLast(s)
    val view = leaderLast(s, w.gen)
    val idxErr = not(UPSTREAM) and indexLost(s)
    val early = mbox.lead < mbox.last and not(missed) and FAULT != "no-condition" and w.cond != view and not(idxErr)
    val last = if (early) view else full
    val ok = not(early) and not(idxErr) and (FAULT == "no-condition" or w.cond == full or missed)
    val stores = ok and not(mbox.full)
    val n = w.items.length()
    val base = mbox.last
    val interlope = batchInFlight and stores
    val split = stores and n > 1 and FAULT == "batch-condition-first-only"
    val stored = if (split) [w.items[0]] else w.items
    val news = copiesFrom(w, stored, w.prev, base, env.now)
    val completes = not(interlope) and not(split)
    val me = nodes.get(w.rep)
    val pd = me.pend.get(s)
    val hears = completes and answered and me.up and me.conn == w.conn and pd.st == "out" and pd.wid == w.wid
    val lastIt = w.items[n - 1]
    val rk = (w.rep, s)
    val g0 = if (stores and not(interlope)) withCopies(ghost, s, w.gen, stored) else ghost
    all {
      wire.contains(w), w.stage == "hub" or w.stage == "taken",
      not(batchInFlight) or (wire.exists(x => x.stage == "rest" and x.sess == s) and not(wire.exists(x => x.stage == "queued"))),
      answered or (completes and allowed("lost")),
      not(noNum) or (allowed("landNoNum") and stores and completes and answered),
      wire' =
        if (interlope) wire.exclude(Set(w)).union(Set({ ...w, stage: "queued" }))
        else if (split) wire.exclude(Set(w)).union(Set({ ...w, items: [lastIt], prev: base + 1, stage: "rest" }))
        else wire.exclude(Set(w)),
      mbox' =
        if (stores and not(interlope))
          { ...mbox, last: base + stored.length(), copies: mbox.copies.union(news), lead: base + stored.length() }
        else if (early) mbox
        else { ...mbox, lead: mbox.last },
      nodes' =
        if (not(hears)) nodes
        else if (stores and noNum) nodes.set(w.rep, onNoNumber(me, w, false))
        else if (stores) nodes.set(w.rep, {
          ...me,
          key: me.key.set(s, markKey(me.key.get(s), base + n, lastIt.gapTo > 0, itLog(lastIt), itSeq(lastIt))),
          sc: me.sc.set(s, itSeq(lastIt) + 1), pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)),
          mseen: max2(me.mseen, base + n),
        })
        else if (ok or idxErr) nodes.set(w.rep, onNoNumber(me, w, ok))
        else nodes.set(w.rep, onRefusal(me, w, last)),
      // A refusal with no number is not counted: the session's mail waits until room returns or its index is repaired.
      ghost' = {
        ...g0,
        refused:
          if (not(hears) or (ok and not(stores)) or idxErr or noNum) ghost.refused
          else ghost.refused.set(rk, if (stores) 0 else ghost.refused.get(rk) + 1),
      },
      env' = if (noNum) spend("landNoNum") else if (answered) env else spend("lost"),
      log' = log, bkt' = bkt, backup' = backup, ses' = ses, priv' = priv,
      rd' = if (stores and not(interlope)) { ...rd, texts: rd.texts.union(livePushes(w, stored)) } else rd,
    }

  // Fault N8: the rest of the batch is stored, then the write that got in on the batch's first copy. The batch's
  // writer hears its answer; the other's answer is lost, and it resolves that.
  action storeRest(x: Write): bool =
    val s = x.sess
    val base = mbox.last
    val q = wire.filter(y => y.stage == "queued")
    val qw = q.fold(x, (a, y) => y)
    val mine = copiesFrom(x, x.items, DIRECT, base, env.now)
    val theirs = if (q == Set()) Set() else copiesFrom(qw, qw.items, qw.prev, base + 1, env.now)
    val me = nodes.get(x.rep)
    val pd = me.pend.get(s)
    val hears = me.up and me.conn == x.conn and pd.st == "out" and pd.wid == x.wid
    val it = x.items[0]
    val g1 = withCopies(ghost, s, x.gen, x.items)
    all {
      wire.contains(x), x.stage == "rest",
      wire' = wire.exclude(Set(x)).exclude(q),
      mbox' = { ...mbox, last: base + 1 + q.size(), copies: mbox.copies.union(mine).union(theirs), lead: base + 1 + q.size() },
      nodes' =
        if (not(hears)) nodes
        else nodes.set(x.rep, {
          ...me, key: me.key.set(s, { ...me.key.get(s), num: base + 1, mlog: it.logId, mseq: it.seq }), sc: me.sc.set(s, it.seq + 1),
          pend: me.pend.set(s, IDLE), dirty: me.dirty.union(Set(s)), mseen: max2(me.mseen, base + 1),
        }),
      ghost' = if (q == Set()) g1 else
        val fs = g1.firstSeen.get((s, mbox.id))
        val u = qw.items[0].uid
        { ...g1, repeats: if (has(fs, u)) g1.repeats.union(Set((s, mbox.id, u))) else g1.repeats,
          firstSeen: if (has(fs, u)) g1.firstSeen else g1.firstSeen.set((s, mbox.id), fs.append(u)) },
      env' = env, log' = log, bkt' = bkt, backup' = backup, ses' = ses, priv' = priv,
      rd' = { ...rd, texts: rd.texts.union(livePushes(x, x.items)).union(if (q == Set()) Set() else livePushes(qw, qw.items)) },
    }

  // ---------------- The read service ----------------

  def rdAlive: bool = rd.on and rd.up and env.now < rd.end + rd.late
  // Point 12: a new connection starts with no list in memory; `late` as for fan-out. A service refuses a connection
  // that has no end; fault W3 serves on it.
  action qConnectAt(noEnd: bool, late: int): bool = all {
    not(rd.paused), not(rdAlive), rd.on or allowed("qstart"),
    not(noEnd) or (allowed("noend") and FAULT == "endless-ok"),
    rd' = {
      ...rd, on: true, conn: rd.conn + 1, end: if (noEnd) NOEND else env.now + LIFE, late: late, up: true,
      lk: FAULT == "new-conn-keeps-list" and rd.lk,
    },
    env' = if (not(rd.on)) spend("qstart") else if (noEnd) spend("noend") else env,
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  action qConnect(noEnd: bool): bool = qConnectAt(noEnd, 0)
  action qRead(stale: bool): bool = all {
    not(rd.paused), rdAlive,
    rd' = { ...rd, lk: true, lpriv: listRead(stale), lat: env.now },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  action qPause: bool = all {
    allowed("pause"), not(rd.paused), rd.on,
    rd' = { ...rd, paused: true }, env' = spend("pause"),
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  action qResume: bool = all {
    rd.paused, rd' = { ...rd, paused: false },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  // A session asks for a copy; the replica judges it by its list and the asking token's rights.
  action qJudge(s: str, a: int): bool =
    val c = copyAt(a)
    val t = c.topic
    all {
      not(rd.paused), rdAlive, c != NOCOPY, c.gapTo == 0, c.sess == s, a >= mbox.first, not(mbox.damaged.contains(a)),
      t != "A" or fresh(rd.lk, rd.lat),
      visibleTo(t, ses.get(s).sees, rd.lpriv),
      rd' = { ...rd, answers: rd.answers.union(Set({ sess: s, uid: c.uid, conn: rd.conn, sgen: ses.get(s).gen })) },
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, ses' = ses, priv' = priv,
    }
  // Point 12: an answer goes out only on the connection on which it was judged, up to the closing connection's last
  // writes; a hub server then holds the text as it holds a copy. Fault W1 sends it on the next connection.
  action qSend(x: Answer): bool = all {
    not(rd.paused), rd.on, rd.up, env.now <= rd.end + rd.late + CLOSING,
    rd.answers.contains(x), x.conn == rd.conn or FAULT == "old-answer-new-conn",
    rd' = {
      ...rd, answers: rd.answers.exclude(Set(x)),
      texts: rd.texts.union(Set({ sess: x.sess, uid: x.uid, sgen: x.sgen, sentAt: env.now, src: "read", stage: "first" })),
    },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  // A live push moves on: from the stream's leader to the session's server, and from there into its queue.
  action qForward(x: Text): bool = all {
    rd.texts.contains(x), x.src == "live", x.stage != "queue",
    rd' = { ...rd, texts: rd.texts.exclude(Set(x)).union(Set({ ...x, stage: if (x.stage == "first") "server" else "queue", sentAt: env.now })) },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
    backup' = backup, ses' = ses, priv' = priv,
  }
  // The text reaches the session's connection; it reaches only a connection of the same rights.
  action qDeliver(x: Text): bool =
    val delivered = ses.get(x.sess).gen == x.sgen
    val leak = delivered and ghost.topic.get(x.uid) == "A" and priv.counted and not(ses.get(x.sess).sees.contains("P"))
    all {
      rd.texts.contains(x), (x.src == "read" and x.stage == "first") or (x.src == "live" and x.stage == "queue"),
      rd' = { ...rd, texts: rd.texts.exclude(Set(x)) },
      ghost' = if (leak) { ...ghost, leaks: ghost.leaks.union(Set((x.sess, x.uid))) } else ghost,
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire,
      backup' = backup, ses' = ses, priv' = priv,
    }

  // ---------------- Steps ----------------

  action envStep: bool = any {
    nondet d = Set(1, 4, MIN, STALL, LIFE).oneOf() tick(d),
    nondet t = TOPICS.oneOf() publish(t),
    nondet s = SESSIONS.oneOf() any {
      nondet ts = TOPICS.powerset().oneOf() follow(s, ts),
      rewrite(s), rehash(s), damage(s), loseIndex(s), sessRead(s),
      nondet k = ghost.rowsHeld.get(s).union(Set(ZERO)).oneOf() rowBack(s, k),
    },
    loseP, close, expire, expireCopy, repair, takeBackup, mboxRestore, fill, room, leaderLag, catchUp, readable,
    // Profile "tinyQuiet" is the quiet log: the 72 hours pass only while the slice has read everything.
    ageLog, all {
      allowed("ageLog"), env.profile != "tinyQuiet" or (bkt.plog == log.id and bkt.pseq == log.last), tick(MAXAGE),
    },
    loseStart, bucketLoss,
    nondet k = (log.first - 1).to(log.last).oneOf() any { logRestore(k), unreadable(k), logCut(k) },
  }

  action replicaStep: bool = nondet r = REPLICAS.oneOf() any {
    pause(r), resume(r), readIds(r), takeover(r), followTail(r), writeKeys(r), writeM(r), writePlace(r), barrier(r),
    nondet s = SESSIONS.oneOf() writeRow(r, s),
    nondet s = SESSIONS.oneOf() rowLandsNoNumber(r, s),
    nondet late = Set(0, CLOCK).oneOf() reconnectAt(r, late),
    nondet stale = Set(false, true).oneOf() readList(r, stale),
    nondet s = SESSIONS.oneOf() any {
      nondet b = Set(false, true).oneOf() handle(r, s, b),
      resend(r, s), resolve(r, s), check(r, s), missingRowGap(r, s),
    },
  }

  action storeStep: bool = all {
    wire != Set(),
    nondet w = wire.oneOf()
    any {
      push(w), take(w), dropTaken(w), storeRest(w),
      nondet answered = Set(true, true, false).oneOf()
      nondet missed = Set(false, FAULT == "raw-header").oneOf()
      nondet noNum = Set(false, allowed("landNoNum")).oneOf()
      storeApply(w, answered, missed, noNum),
    },
  }

  action readerStep: bool = any {
    nondet e = Set(false, true).oneOf() nondet late = Set(0, CLOCK).oneOf() qConnectAt(e, late),
    nondet stale = Set(false, true).oneOf() qRead(stale),
    qPause, qResume,
    nondet s = SESSIONS.oneOf() nondet a = mbox.first.to(mbox.last).oneOf() qJudge(s, a),
    all { rd.answers != Set(), nondet x = rd.answers.oneOf() qSend(x) },
    all { rd.texts != Set(), nondet x = rd.texts.oneOf() any { qForward(x), qDeliver(x) } },
  }

  // ---------------- The read service's heartbeat (draft v117 point 8) ----------------

  // The whole list that the library sends again and the read service stores: it rests on none, counts from its own new
  // number, and carries `first_write` (`fwr`), so a session without a row is not new by it (spec v108 R2 (1)).
  def wbList(u: int, s: str, ts: Set[str], q: int): Entry =
    { ...listEntry(u, s, ts, ses.get(s).gen, ses.get(s).sees, q, 0), fwr: true }

  // At each heartbeat that asks for mail, the read service reads the session's list in the log at the leader. With
  // none, it notes the open gap in the session's record, stores the whole list that the library sends again (it rests
  // on none, and never calls the session new), and holds its answer; the gap reaches up to the number before that list,
  // and stays in the record, so each later answer names it. With a list there, the answer names the record's open gap,
  // if any. The service also compares the identity of fan-out's bucket that the record holds with the bucket's present
  // one: where they differ, it writes the open gap with a time and no number and the new identity in one write of the
  // record, and the answer names that gap too (draft, table of losses, "Fan-out's bucket, and it comes back empty";
  // INFRA-8632 b1ed39e5). Such a gap moves no row and hides no stored copy. The record notes the bucket's identity
  // before the session's first list is stored. Only profiles with "heartbeat" have the step, and only for a session
  // that has had a list. Faults: SV1 answers without a gap; SV2's list sent again calls the session new, so the service
  // notes and names no gap (in the model the same as SV1); SV3 answers from memory, taking the list as standing; SV4
  // names the gap only in its answer; VB1 notes the new identity of the bucket without the gap; VB2 notes the bucket's
  // identity first after the session's first list (`noteBid`).
  action heartbeat(s: str): bool =
    val q = log.last + 1
    val b = newestBefore(s, q)
    val u = env.uid + 1
    val noGap = FAULT == "answer-without-gap" or FAULT == "sent-again-new"
    val none = listAt(s, q) == NOLIST and FAULT != "answer-from-memory"
    val moved = rd.bidRec.get(s) != 0 and rd.bidRec.get(s) != bkt.bid
    val rd1 = {
      ...rd, bidRec: if (moved) rd.bidRec.set(s, bkt.bid) else rd.bidRec,
      tgap: if (moved and FAULT != "bid-without-gap") rd.tgap.set(s, env.now) else rd.tgap,
    }
    val ans = if (none and not(noGap)) q - 1 else rd.hbGap.get(s)
    val nd = ghost.noted.union(if (moved and FAULT != "bid-without-gap") Set((s, -1)) else Set())
      .union(if (none and not(noGap)) Set((s, q - 1)) else Set())
    all {
      budgetsOf(env.profile).get("heartbeat") > 0, b > 0, rd.hbAns.get(s) < 0,
      if (not(none)) all {
        rd' = { ...rd1, hbAns: rd.hbAns.set(s, ans) }, log' = log, env' = env,
      } else all {
        log' = { ...log, last: q, ents: log.ents.put(q, wbList(u, s, ent(b).topics, q)) },
        env' = { ...env, uid: u, stored: stamp },
        rd' = {
          ...rd1,
          hbGap: if (noGap or FAULT == "gap-only-in-answer") rd.hbGap else rd.hbGap.set(s, q - 1),
          hbAns: rd.hbAns.set(s, ans),
        },
      },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, ses' = ses, priv' = priv,
      ghost' = {
        ...ghost, asked: if (ghost.unanswered.contains(s)) ghost.asked.union(Set(s)) else ghost.asked.exclude(Set(s)),
        noted: nd, pageMiss: if (missed(nd, s, ans, rd1.tgap.get(s))) ghost.pageMiss.union(Set(s)) else ghost.pageMiss,
      },
    }
  // Fault VB2: the record notes the bucket's identity only after the session's first list stands.
  action noteBid(s: str): bool = all {
    rd.bidRec.get(s) == 0, newestBefore(s, log.last + 1) > 0,
    rd' = { ...rd, bidRec: rd.bidRec.set(s, bkt.bid) },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, backup' = backup,
    ses' = ses, priv' = priv,
  }
  // An answer or a page lacks a gap that the service had noted for s when it decided it: a number gap below the noted
  // number, or no gap with a time where one was noted. An answer decided before a gap was noted may lack it (the
  // draft sends an answer only to the connection that asked, and the gap stays in the record: RecordKeepsGap).
  pure def missed(n: Set[(str, int)], s: str, hb: int, t: int): bool =
    n.exists(g => g._1 == s and ((g._2 > 0 and hb < g._2) or (g._2 < 0 and t < 0)))
  // An answer decided before the loss and delivered after it does not end the exception of AtLeastOnce (`asked`).
  // The answer reaches the session.
  action hbAnswer(s: str): bool = all {
    rd.hbAns.get(s) >= 0,
    rd' = { ...rd, hbAns: rd.hbAns.set(s, -1) },
    ghost' = {
      ...ghost, unanswered: if (ghost.asked.contains(s)) ghost.unanswered.exclude(Set(s)) else ghost.unanswered,
      told: if (rd.hbAns.get(s) > 0) ghost.told.union(Set((s, log.id, rd.hbAns.get(s)))) else ghost.told,
      timeTold: if (rd.tgap.get(s) >= 0) ghost.timeTold.union(Set((s, log.id, rd.tgap.get(s)))) else ghost.timeTold,
    },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, ses' = ses,
    priv' = priv,
  }
  // A sign-in (draft v140 point 4; INFRA-8632 f1e29b9b, point 3): the service reads the session's list in the log and
  // compares the identity of fan-out's bucket that the record holds with the bucket's present one, each as at a
  // heartbeat, and then hands out the session's first page at once, the sign-in's answer: the record's open gaps
  // before the copies. Faults SV1-SV4 and VB1 act here as at a heartbeat; fault SV5 hands out the page before the
  // comparison of the identity.
  action signIn(s: str): bool =
    val q = log.last + 1
    val b = newestBefore(s, q)
    val u = env.uid + 1
    val noGap = FAULT == "answer-without-gap" or FAULT == "sent-again-new"
    val none = listAt(s, q) == NOLIST and FAULT != "answer-from-memory"
    val moved = rd.bidRec.get(s) != 0 and rd.bidRec.get(s) != bkt.bid
    val noteT = moved and FAULT != "bid-without-gap"
    val tg = if (noteT) env.now else rd.tgap.get(s)
    val pt = if (FAULT == "page-before-bid") rd.tgap.get(s) else tg
    val hb = if (none and not(noGap)) q - 1 else rd.hbGap.get(s)
    val nd = ghost.noted.union(if (noteT) Set((s, -1)) else Set())
      .union(if (none and not(noGap)) Set((s, q - 1)) else Set())
    all {
      budgetsOf(env.profile).get("heartbeat") > 0, b > 0,
      log' = if (none) { ...log, last: q, ents: log.ents.put(q, wbList(u, s, ent(b).topics, q)) }
        else log,
      env' = if (none) { ...env, uid: u, stored: stamp } else env,
      rd' = {
        ...rd, bidRec: if (moved) rd.bidRec.set(s, bkt.bid) else rd.bidRec, tgap: rd.tgap.set(s, tg),
        hbGap: if (none and not(noGap or FAULT == "gap-only-in-answer")) rd.hbGap.set(s, q - 1) else rd.hbGap,
      },
      ghost' = {
        ...ghost, noted: nd, unanswered: ghost.unanswered.exclude(Set(s)),
        told: if (hb > 0) ghost.told.union(Set((s, log.id, hb))) else ghost.told,
        timeTold: if (pt >= 0) ghost.timeTold.union(Set((s, log.id, pt))) else ghost.timeTold,
        pageMiss: if (missed(nd, s, hb, pt)) ghost.pageMiss.union(Set(s)) else ghost.pageMiss,
      },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, backup' = backup, ses' = ses, priv' = priv,
    }
  // The service stops before its answer is out, or the answer is lost: what it held in memory is gone.
  action hbStop(s: str): bool = all {
    rd.hbAns.get(s) >= 0,
    rd' = { ...rd, hbAns: rd.hbAns.set(s, -1) },
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, backup' = backup,
    ses' = ses, priv' = priv,
  }
  action serviceStep: bool = nondet s = SESSIONS.oneOf() any { heartbeat(s), hbAnswer(s), hbStop(s), noteBid(s), signIn(s) }

  action systemStep: bool = any { envStep, replicaStep, storeStep, readerStep, serviceStep }

  // ---------------- Properties ----------------

  // P1, P3: each message that a session is to get, at or below the slice's place, has a copy in its mailbox under
  // the current mailbox identity (one that ended by age counts: P1's 72 hours ended), or a gap was told for that
  // session from a place at or before it, with no list of the session in between (T5's rule), or a gap entry of the
  // session tells that its number ended unread (draft v87 point 2), or a gap that the read service named in an answer
  // to that session reaches it: one with a number up to it, or one with a time and no number, for a message that the
  // log no longer holds. The one exception: a session that lost its lists in a loss of the log's start, or had a list
  // when fan-out's bucket came back empty (`unanswered`), until the read service has answered it once since; before
  // that it is only not told yet. The model has no alarm for a slice that stands still; the observation
  // `unansweredSeen` shows that runs reach that exception.
  def gapCovers(s: str, q: int): bool = ghost.gaps.exists(g => g._1 == s and g._2 == log.id and g._3 <= q
    and not(g._3.to(q - 1).exists(p => p >= log.first and p <= log.last and ent(p).kind == "list" and ent(p).sess == s)))
  def toldBefore(s: str, q: int, at: int): bool = copiesOf(s).exists(d =>
    d.gapTo > 0 and d.gapLog == log.id and d.gapFrom <= q and q <= d.gapTo and d.at < at)
  def serviceTold(s: str, q: int): bool = ghost.told.exists(g => g._1 == s and g._2 == log.id and q <= g._3)
  // A gap with a time and no number covers only a message that the log no longer holds, stored before that time:
  // what the log still holds is still owed.
  def timeTold(s: str, q: int): bool =
    q < log.first and ghost.timeTold.exists(g => g._1 == s and g._2 == log.id and utime(ent(q).uid) / SUB <= g._3)
  val AtLeastOnce: bool =
    bkt.plog != log.id or 1.to(bkt.pseq).forall(q =>
      q > log.last or ent(q).kind != "msg" or SESSIONS.forall(s =>
        toGet(s, ent(q).uid) implies (held(s, ent(q).uid) or gapCovers(s, q) or toldBefore(s, q, mbox.last + 1)
          or serviceTold(s, q) or timeTold(s, q) or ghost.unanswered.contains(s))))

  // L63: within one mailbox identity, the first copies of the messages that a session is to get rise in source order.
  val Order: bool = ghost.firstSeen.keys().forall(k =>
    val l = ghost.firstSeen.get(k).select(u => toGet(k._1, u))
    l.indices().forall(i => i == 0 or l[i - 1] < l[i]))

  // No gap entry tells a number that the log still holds.
  val NoGapForStoredMessage: bool = mbox.copies.forall(c => c.gapTo == 0 or c.gapLog != log.id or c.gapTo < log.first)

  // Draft v140 point 4 (INFRA-8632 2f0b1449): a gap entry that fan-out writes comes before any later copy of its
  // session. A message that ended by age before the slice's stored place passed it, and that a session was to get, is
  // held by the session or told by one of its gap entries before any copy of a later message. Left out: the messages
  // that had so ended when fan-out's bucket came back empty, or that so end while it holds no place, which fan-out no
  // longer knows; the read service tells them (ServiceGapFirst, AtLeastOnce). Left out too: a message of a session
  // whose lists a loss of the log's start took, where a gap of the read service reaches it. Fan-out does not know that
  // session there, and the session "hears of a gap at its next heartbeat or sign-in" (the parent, "A limit of this
  // sign").
  val GapEntryFirst: bool = SESSIONS.forall(s => copiesOf(s).forall(c => c.gapTo > 0 or c.logId != log.id or
    ghost.unread.forall(a => a._1 != log.id or a._2 >= c.seq or not(toGet(s, ent(a._2).uid)) or ghost.lostUnread.contains(a)
      or (ghost.lost.contains(s) and serviceTold(s, a._2))
      or copiesOf(s).exists(d => d.uid == ent(a._2).uid and d.at < c.at) or toldBefore(s, a._2, c.at))))
  // Draft v140 point 4: a gap that the read service notes after a loss (of the log's start or of fan-out's bucket; the
  // model loses no session record) is told with the answer to the next heartbeat or sign-in, and from then on each
  // answer and page that the service decides names it before the copies.
  val ServiceGapFirst: bool = ghost.pageMiss == Set()
  // Caller's check beside it: once the service has noted a gap, the session's record keeps it until the session has
  // been told of it (the model never takes a gap out of the record).
  val RecordKeepsGap: bool = ghost.noted.forall(g => if (g._2 > 0)
    rd.hbGap.get(g._1) >= g._2 or ghost.told.exists(t => t._1 == g._1 and t._3 >= g._2)
    else rd.tgap.get(g._1) >= 0 or ghost.timeTold.exists(t => t._1 == g._1))

  // Draft v87 point 2: a gap entry tells a number that no earlier copy or entry of the session under that log
  // identity has reached. So no session is told twice, and none that was served past the number is told. A
  // missing-row gap names no log number, so this does not apply to it.
  val GapOnce: bool = SESSIONS.forall(s => copiesOf(s).forall(e => e.gapTo == 0 or e.gapLog == 0 or copiesOf(s).forall(c =>
    c.at >= e.at or cLog(c) != e.gapLog or cSeq(c) < e.gapTo)))

  // C30 (INFRA-8632 77a77e60, cb9b3e87): each loss is told. A copy that ended unread is never read past with no
  // notice: when the session's program reads on past it, a gap entry comes next, or the next copy's "copy before" is
  // not its place.
  val LossTold: bool = ghost.silent == Set()

  // Draft v96 point 2 (row 6 of INFRA-8632 81d4fa47) and v105: no gap entry is sent while the slice's place shows the
  // sign: the message at the place, below the log's first number, is less than 71 hours old, or the place's last write
  // that said that nothing was left to read is, with the first number more than one above the place. Age removes
  // nothing there, so the log lost it, and the sign stands instead. (Where both are 71 hours old or older, a loss above
  // the place is told as the gap: the draft's table cannot tell it from age there, and the property does not ask it to.)
  val GapNotForLoss: bool = ghost.young == Set()

  // P5: once P counts as private, no connection whose token does not see it receives its text: by the read service,
  // or by NATS's live push of a stored copy (judged when the hub server passes it on).
  val LiveSecrecy: bool = ghost.leaks == Set()
  // Point 11's claim for fan-out's path: no copy of P's message for a session that does not see P is stored after P
  // counts as private.
  val LateCopySecrecy: bool = ghost.lateStores == Set()

  // Point 4's claim: no two copies of one message for one session under one mailbox identity, but for a restore of the
  // log (`isRepeat`).
  val NoRepeat: bool = ghost.repeats == Set()

  // 01287e32: whenever no takeover is under way, each session's number in envoy_fanout is at least its newest copy's,
  // except for the owner's batch in progress: a write of the session that it has not heard back from or not resolved
  // yet, copies whose keys it has not written yet, or a copy of a message that its place for the session has not
  // passed yet, which it meets again when it handles that message.
  def takeoverUnderWay: bool =
    bkt.owner == "" or (
      val o = nodes.get(bkt.owner)
      o.paused or not(alive(o)) or o.role != "owner" or not(o.idRead) or not(followerDone(o)))
  val NumberCurrent: bool =
    val o = nodes.get(if (bkt.owner == "") "r1" else bkt.owner)
    takeoverUnderWay or SESSIONS.forall(s =>
      val c = copyAt(newestAt(s))
      bkt.keys.get(s).num >= c.at or o.dirty.contains(s) or o.pend.get(s).st != "idle"
        or (cLog(c) == log.id and o.sc.get(s) <= cSeq(c)))

  // Point 3 and point 5's read back: each copy names the copy before it on <sess>.*, by its number, or as "the one
  // directly before me" for a later copy of a batch.
  val ChainIntact: bool = SESSIONS.forall(s =>
    val cs = copiesOf(s)
    cs.forall(b =>
      val before = cs.filter(a => a.at < b.at)
      before == Set() or b.prev == DIRECT or b.prev == maxOf(before.map(x => x.at))))

  // Version 24, point 3: "NATS gives a batch numbers without a hole", so "the one directly before me" is the copy
  // whose number is one less.
  val BatchWithoutHole: bool = mbox.copies.forall(b => b.prev != DIRECT or copyAt(b.at - 1).sess == b.sess)

  // The read service finds a session's copies from the newest one back, since each names the one before it (the
  // draft, "Read", point 4; "Live", point 3): from the session's newest copy that the mailbox holds, the walk by the
  // copies before reaches every copy of the session that the mailbox holds.
  def walkBack(s: str): Set[int] =
    val cs = copiesOf(s).filter(c => c.at >= mbox.first)
    cs.fold((maxOf(cs.map(c => c.at)), Set()), (acc, c0) =>
      val cur = acc._1
      val c = copyAt(cur)
      if (cur < mbox.first or cur <= 0 or c.sess != s) (0, acc._2)
      else (if (c.prev == DIRECT) cur - 1 else c.prev, acc._2.union(Set(cur))))._2
  val WalkBackComplete: bool =
    SESSIONS.forall(s => copiesOf(s).filter(c => c.at >= mbox.first).map(c => c.at).subseteq(walkBack(s)))

  // A bounded stand-in for "the session's mail goes on": no write of one session is refused more than four times in a row.
  val MailGoesOn: bool = ghost.refused.keys().forall(k => ghost.refused.get(k) <= MAX_REFUSED)

  // The sign that the log has lost its end (draft v81 line 204, v87 point 2): once the log has lost messages from its
  // end with no server saying so, a slice taken over after that does not let its place pass the highest log number
  // that a copy of such a message names, unless the sign stands. A place that had passed that number before the
  // takeover is the case of the other sign (another message, or none, at the slice's place), which the model leaves
  // out.
  val LostEndSigned: bool =
    val h = maxOf(mbox.copies.filter(c => c.logId == log.id and ghost.cut.contains(c.uid)).map(c => c.seq))
    ghost.lookFrom < 0 or bkt.sign or bkt.plog != log.id or h <= ghost.lookFrom or bkt.pseq < h

  // No false sign: the sign stands only after the log lost a message under the identity it had when the sign was
  // raised (a removal by age is no loss).
  val SignOnlyAfterLoss: bool = not(bkt.sign) or ghost.cutLogs.contains(ghost.signLog)

  // Every property above, so that the TLA+ that Quint compiles keeps each one for TLC's configuration.
  val wayAChecks: bool = AtLeastOnce and Order and NoGapForStoredMessage and NoRepeat and NumberCurrent and ChainIntact
    and MailGoesOn and WalkBackComplete and LostEndSigned and SignOnlyAfterLoss and GapEntryFirst and ServiceGapFirst
    and RecordKeepsGap and GapOnce and GapNotForLoss and LossTold

  // ---------------- Observations: each shows that runs reach a case of the profile list ----------------

  // Two owners with a pause: a former owner's write is in flight while another holds the owner key.
  val twoOwnersSeen: bool = wire.exists(w => w.rep != bkt.owner and nodes.get(w.rep).role == "owner")
  // A change of rights between two copies: a session holds copies under two hashes.
  val rightsChangeSeen: bool = SESSIONS.exists(s => copiesOf(s).map(c => c.gen).size() >= 2)
  // A project turning private with a late copy in flight: a copy of topic A for s2, judged before the closing, is in
  // flight while P is closing.
  val lateCopySeen: bool = closed and wire.exists(w => w.sess == "s2" and w.items.indices().exists(i => ghost.topic.get(w.items[i].uid) == "A"))
  // A hub server that stood still: a copy stored after the connection it was sent on ended.
  val stallSeen: bool = closed and mbox.copies.exists(c => c.st >= priv.closedAt and c.st > nodes.get("r1").end and c.st > nodes.get("r2").end)
  // A copy that a stream without quorum took is waiting while P is closing.
  val takenSeen: bool = closed and wire.exists(w => w.stage == "taken")
  // A read service replica that judged a read of topic A before the closing is paused with it after P counts as private.
  val readPausedSeen: bool = priv.counted and rd.paused and rd.answers.exists(x => ghost.topic.get(x.uid) == "A" and x.sess == "s2")
  // A replica that starts during the change and serves.
  val startDuringChangeSeen: bool =
    closed and not(priv.counted) and rdAlive and rd.end - LIFE >= priv.closedAt and rd.answers != Set()
  // A leader that is behind: a list read after the closing that does not name P.
  val staleListSeen: bool =
    closed and ((rd.lk and rd.lat >= priv.closedAt and not(rd.lpriv)) or
      REPLICAS.exists(r => nodes.get(r).lk and nodes.get(r).lat >= priv.closedAt and not(nodes.get(r).lpriv)))
  // A restore of the log: a copy under the restored log's identity.
  val logRecopySeen: bool = log.id == 2 and mbox.copies.exists(c => c.logId == 2)
  // A restore of the mailbox stream: a copy stored under the new identity beyond the backup.
  val mboxRecopySeen: bool = mbox.id == 2 and mbox.last > backup.mbox.last and mbox.copies.exists(c => c.at > backup.mbox.last)
  // An unloadable last copy: a copy stored while its session's index cannot be loaded, or after a damaged last copy.
  val unloadableSeen: bool = mbox.copies.exists(c =>
    mbox.noIndex.exists(d => d._1 == c.sess and c.at > d._2) or mbox.damaged.exists(d => copyAt(d).sess == c.sess and d < c.at))
  // A session whose copies all ended by age gets its next one.
  val agedOutSeen: bool = mbox.copies.exists(c => c.prev > 0 and c.prev < mbox.first and c.at >= mbox.first and
    not(mbox.copies.exists(x => x.sess == c.sess and x.at > c.prev and x.at < c.at)))
  // A slice that is behind while a list is written again: the log has passed an older list of one session, and keeps
  // another session's older list beside its renewal above the slice's place.
  val behindListSeen: bool = log.first > 1 and bkt.plog == log.id and
    (bkt.pseq + 1).to(log.last).exists(q => ent(q).kind == "list" and listIn(log, ent(q).sess, q).kind == "list")
  // A batch: a copy that names the one directly before it.
  val batchSeen: bool = mbox.copies.exists(c => c.prev == DIRECT)
  // allMeet: a former owner's write is in flight while another holds the owner key, the restored mailbox stream is
  // full, all at once.
  val allMeetSeen: bool = twoOwnersSeen and mbox.full and mbox.id >= 2
  // The first modeler's F1 case: a former owner's write is in flight while its session's newest copy lies in a block
  // whose index cannot be loaded (upstream NATS names a lower number for that session; the hub's build an error).
  val lostIndexLateWriteSeen: bool = wire.exists(w =>
    w.rep != bkt.owner and nodes.get(w.rep).role == "owner" and mbox.noIndex.exists(d => d._1 == w.sess)
      and natsLast(w.sess) < newestAt(w.sess))
  // A read by number at a leader that lags: an owner decides a refusal while the leader has not applied every copy.
  val lagReadSeen: bool = mbox.lead < mbox.last and REPLICAS.exists(r => SESSIONS.exists(s => nodes.get(r).pend.get(s).st == "check"))
  // T5's case: a takeover found a session with no list that counted at the slice's place, and gave it a gap.
  val listEndsSeen: bool = ghost.gaps != Set()
  // Item 10's case: an owner stands at a message that it cannot read.
  val badEntrySeen: bool =
    REPLICAS.exists(r => nodes.get(r).role == "owner" and SESSIONS.exists(s => env.bad.contains(nodes.get(r).sc.get(s))))
  // LogCut's cases: a takeover after the log lost its end below a stored copy; the sign raised.
  val cutTakeoverSeen: bool =
    ghost.lookFrom >= 0 and mbox.copies.exists(c => c.logId == log.id and ghost.cut.contains(c.uid))
  val lostEndSignSeen: bool = bkt.sign
  // The age case: a takeover 72 hours on, after the log removed its first message (number 3) by its age.
  val agedTakeoverSeen: bool = ghost.takeoverAt >= MAXAGE and log.first > 3
  // The sign after a server that lost its files leads: no loss of the log's end.
  val startSignSeen: bool = bkt.sign and ghost.cut == Set()
  // The exception of AtLeastOnce: a session whose lists a loss of the log's start took, with no answer of the read
  // service since; and a gap that the read service named.
  val unansweredSeen: bool = ghost.unanswered != Set()
  val serviceGapSeen: bool = ghost.told != Set()
  val timeGapSeen: bool = ghost.timeTold != Set()
  // Profile "tinyRow": no copy of s1 stored after its row fell back (TLC breaking it shows the case reached).
  val noCopyAfterRowBack: bool = ghost.rowBackAt < 0 or copiesOf("s1").forall(c => c.at <= ghost.rowBackAt)
  // Profile "tinyNoNum": no write was stored and answered "refused, no number" (TLC breaking it shows the step fired).
  val noLandedNoNumber: bool = env.budget.get("landNoNum") == 2
}

// Every profile, for simulation; `--init` picks one profile alone.
module wayASim {
  import wayA.*
  action init = nondet p = PROFILES.oneOf() initProfile(p)
  action initTwoOwners = initProfile("twoOwners")
  action initRights = initProfile("rights")
  action initLateCopy = initProfile("lateCopy")
  action initNoQuorum = initProfile("noQuorum")
  action initReadPause = initProfile("readPause")
  action initReplicaStarts = initProfile("replicaStarts")
  action initStaleLeader = initProfile("staleLeader")
  action initLogRestore = initProfile("logRestore")
  action initMboxRestore = initProfile("mboxRestore")
  action initUnloadable = initProfile("unloadable")
  action initAgedOut = initProfile("agedOut")
  action initBehindList = initProfile("behindList")
  action initTakeoverClose = initProfile("takeoverClose")
  action initAllMeet = initProfile("allMeet")
  action initLeaderLag = initProfile("leaderLag")
  action initListEnds = initProfile("listEnds")
  action initBadEntry = initProfile("badEntry")
  action initLogCut = initProfile("logCut")
  action step = systemStep
}

// TLC's runs of one profile each, since TLC starts from `init`: the profiles with a takeover, a pause or a lost answer.
module wayATwoOwnersTlc {
  import wayA.*
  action init = initProfile("twoOwners")
  action step = systemStep
  val checks: bool = wayAChecks
}
module wayALogCutTlc {
  import wayA.*
  action init = initProfile("logCut")
  action step = systemStep
  val checks: bool = wayAChecks
}
// Profile "tiny" with writes that are stored and answered "refused, no number", at most twice (torx#65).
module wayATinyNoNumTlc {
  import wayA.*
  action init = initProfile("tinyNoNum")
  action step = systemStep
  val checks: bool = wayAChecks and noLandedNoNumber
}
// Profile "tiny" with the fall-back of a row, at most twice (INFRA-7052 c41cacb9, row C30).
module wayATinyRowTlc {
  import wayA.*
  action init = initProfile("tinyRow")
  action step = systemStep
  val checks: bool = wayAChecks and noCopyAfterRowBack
}
// C30: from `initRowLoss`, a row that falls back to an earlier value of its own or is gone (INFRA-8632 77a77e60,
// cb9b3e87), with one session (sessions-wa/one.patch) in mode "single-own".
module wayARowLossTlc {
  import wayA.*
  action init = initRowLoss("rowLoss")
  action step = systemStep
  val checks: bool = wayAChecks
}
// The same, where the row can only be gone.
module wayARowLossZeroTlc {
  import wayA.*
  action init = initRowLoss("rowLossZero")
  action step = systemStep
  val checks: bool = wayAChecks
}
// The aged starts (profiles "rowAged" and "rowAgedZero").
module wayARowAgedTlc {
  import wayA.*
  action init = initRowLoss("rowAged")
  action step = systemStep
  val checks: bool = wayAChecks
}
module wayARowAgedZeroTlc {
  import wayA.*
  action init = initRowLoss("rowAgedZero")
  action step = systemStep
  val checks: bool = wayAChecks
}
// Rule A's aged start with one message to come (profile "rowAgedPub").
module wayARowAgedPubTlc {
  import wayA.*
  action init = initRowLoss("rowAgedPub")
  action step = systemStep
  val checks: bool = wayAChecks
}
// The smallest profile, which TLC can check to its end: run with one session (`./run-wa.sh tiny`).
module wayATinyTlc {
  import wayA.*
  action init = initProfile("tiny")
  action step = systemStep
  val checks: bool = wayAChecks
}
// The same with a loss of the log's start, a loss of fan-out's bucket, or the quiet log (`./run-wa.sh repairs`).
module wayATinyLossTlc {
  import wayA.*
  action init = initProfile("tinyLoss")
  action step = systemStep
  val checks: bool = wayAChecks
}
// A sign-in after a loss of the log's start (profile "tinyLoss", one session): A at 2; the start, with s1's list and
// A, is lost; r1 goes on past it; s1 signs in. The service finds no list, stores the list at 3, notes the gap up to 2
// and names it on the page, which covers A (TLC's case, out/longrun/tinyLoss-v140-tlc.log, which broke AtLeastOnce
// while the sign-in did not read the list).
module wayATinyLossRuns {
  import wayA.*
  run signInAfterLossCaseTest =
    initProfile("tinyLoss").then(publish("A")).then(tick(MAXAGE)).then(loseStart).then(reconnect("r1"))
      .then(readIds("r1")).then(handle("r1", "s1", false))
      .then(if (MODE == "batch") writeKeys("r1") else writePlace("r1")).then(signIn("s1"))
      .expect(AtLeastOnce and ServiceGapFirst and ghost.told.exists(g => g._1 == "s1" and g._3 == 2) and log.last == 3
        and bkt.pseq == 2)
}
module wayATinyLostTlc {
  import wayA.*
  action init = initProfile("tinyLost")
  action step = systemStep
  val checks: bool = wayAChecks
}
// Scripted runs of the lost bucket with the read service's heartbeat (profile "tinyLost", one session by
// sessions-wa/one.patch): list at 1, A at 2, its repeat at 3; 72 hours; age removes 1 and A; the bucket comes back
// empty; r1 starts at a lost place; s1's heartbeat is answered. On the form the answer names a gap with a time, which
// covers A. Fault VB2 notes the bucket's identity first after s1's list, here after the loss: no gap, and A is lost.
// At a sign-in instead of the heartbeat the page names the same gap; fault SV5 hands it out before the comparison.
module wayATinyLostRuns {
  import wayA.*
  action lostBucket: bool =
    initProfile("tinyLost").then(publish("A")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog).then(ageLog)
      .then(bucketLoss)
  action heard: bool =
    reconnect("r1").then(readIds("r1")).then(takeover("r1")).then(heartbeat("s1")).then(hbAnswer("s1"))
  run bucketHeardCaseTest = lostBucket.then(heard).expect(AtLeastOnce and timeGapSeen and bkt.pseq == 2)
  run bidNotedLateFaultTest = lostBucket.then(noteBid("s1")).then(heard).expect(not(AtLeastOnce))
  run signInCaseTest = lostBucket.then(signIn("s1"))
    .expect(AtLeastOnce and ServiceGapFirst and timeGapSeen and ghost.noted == Set(("s1", -1)))
  run pageBeforeBidFaultTest = lostBucket.then(signIn("s1")).expect(not(ServiceGapFirst))
  // tinyLost-v140c's case: the bucket is lost before age removes A, so A ends while the bucket holds no place and
  // fan-out no longer knows it; r1 starts at a lost place and copies B before s1 hears of A (decision (a)); s1's
  // heartbeat then names a gap with a time, which covers A.
  action pushOne = all { wire.exists(w => w.stage == "client"), nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeOne =
    all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, true, false, false) }
  run bucketThenAgeCaseTest =
    initProfile("tinyLost").then(publish("A")).then(publish("B")).then(rewrite("s1")).then(tick(MAXAGE)).then(ageLog)
      .then(bucketLoss).then(ageLog).then(reconnect("r1")).then(readIds("r1")).then(takeover("r1"))
      .then(handle("r1", "s1", false)).then(pushOne).then(storeOne)
      .then(all { GapEntryFirst, heartbeat("s1") }).then(hbAnswer("s1"))
      .expect(GapEntryFirst and ServiceGapFirst and AtLeastOnce and timeGapSeen and mbox.copies.size() == 1)
}
module wayATinyQuietTlc {
  import wayA.*
  action init = initProfile("tinyQuiet")
  action step = systemStep
  val checks: bool = wayAChecks
}
module wayATakeoverCloseTlc {
  import wayA.*
  action init = initProfile("takeoverClose")
  action step = systemStep
  val checks: bool = wayAChecks
}
module wayALeaderLagTlc {
  import wayA.*
  action init = initProfile("leaderLag")
  action step = systemStep
  val checks: bool = wayAChecks
}
module wayABadEntryTlc {
  import wayA.*
  action init = initProfile("badEntry")
  action step = systemStep
  val checks: bool = wayAChecks
}
module wayALogRestoreTlc {
  import wayA.*
  action init = initProfile("logRestore")
  action step = systemStep
  val checks: bool = wayAChecks
}
module wayAAllMeetTlc {
  import wayA.*
  action init = initProfile("allMeet")
  action step = systemStep
  val checks: bool = wayAChecks
}

// Scripted runs of the planted faults that the random search reaches rarely or not at all. Each runs on a copy of
// the model with its fault's patch (`./run-wa.sh runs`), where it passes. On the form itself the run's fault step is
// not enabled or its expectation does not hold, so the same run fails (out/wa-runs-base.txt).
module wayARuns {
  import wayA.*

  action pushAny = all { wire.exists(w => w.stage == "client"), nondet w = wire.filter(x => x.stage == "client").oneOf() push(w) }
  action storeAny = all { wire.exists(w => w.stage != "client"), nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, true, false, false) }
  action takeAny = all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() take(w) }
  action sendAny = all { rd.answers != Set(), nondet x = rd.answers.oneOf() qSend(x) }
  // Fan-out's write of its state after a round: in mode "batch" the batch; in the modes "single" and "single-own" each
  // session's row that is to be written, then m, then the place, single writes in that order. Each one with nothing to
  // write is left out.
  action unchangedAll = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest }
  def owns(r: str): bool = nodes.get(r).role == "owner"
  action rowOr(r: str, s: str): bool = if (owns(r) and nodes.get(r).dirty.contains(s)) writeRow(r, s) else unchangedAll
  action mOr(r: str): bool = if (owns(r) and mPos(nodes.get(r)) > bkt.m) writeM(r) else unchangedAll
  action placeOr(r: str): bool =
    if (owns(r) and (placePos(nodes.get(r)) != bkt.pseq or bkt.plog != log.id)) writePlace(r) else unchangedAll
  action wk(r: str): bool =
    if (MODE == "batch") writeKeys(r) else rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r)).then(placeOr(r))
  pure def deliverable(x: Text): bool = (x.src == "read" and x.stage == "first") or (x.src == "live" and x.stage == "queue")
  action deliverAny = all { rd.texts.exists(deliverable), nondet x = rd.texts.filter(deliverable).oneOf() qDeliver(x) }
  action forwardAny = all {
    rd.texts.exists(x => x.src == "live" and x.stage != "queue"),
    nondet x = rd.texts.filter(x => x.src == "live" and x.stage != "queue").oneOf() qForward(x),
  }
  // r1 judges u3, a message of P, for s2 while P is public: s1's record, s2's record, then the message.
  action s2GetsU3 =
    publish("A").then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
  // r1's connection has ended: it opens the next one and reads the identities and the owner key.
  action r1Again = reconnect("r1").then(readIds("r1"))
  // From a closing at r1's first connection, the whole wait, with r1 on a new connection at its end.
  action waitOut = tick(FULL_WAIT).then(r1Again)
  // One more refusal of r2's write for s1, or of r1's, and the read that decides it.
  action again(r: str, s: str): bool = resend(r, s).then(pushAny).then(storeAny).then(check(r, s))

  // The store applies the one write of replica r that a hub server holds or a stream took.
  action storeFrom(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage != "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage != "client").oneOf() storeApply(w, true, false, false),
  }
  // torx#65: r1's copy of A for s1 is stored, but r1 hears "refused, no number". It sends it again on the same
  // condition; the store refuses that, naming the copy's number; r1 reads that copy, finds its own, and goes on: one
  // copy, and r1 has passed A.
  run landedNoNumberCaseTest =
    initProfile("tinyNoNum").then(publish("A")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(all {
        wire.exists(w => w.stage != "client"),
        nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, true, false, true),
      })
      .then(resend("r1", "s1")).then(pushAny).then(storeAny).then(check("r1", "s1"))
      .expect(allHold and mbox.copies.size() == 1 and nodes.get("r1").pend.get("s1").st == "idle"
        and nodes.get("r1").sc.get("s1") == 3)

  // N8: r1 sends u3 and u4 for s1 in one batch and pauses; with the condition on the first copy only, the batch is in
  // flight after its first copy. r2 takes over; at its first write for s1 it reads the session's newest copy, the
  // batch's first (rule B), skips u3 and writes u4 on its number, which is checked against the state after the batch's
  // first copy; the batch's rest lands after it: u4 twice.
  run batchConditionFirstOnlyTest =
    initProfile("twoOwners")
      .then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", true))
      .then(pushAny).then(pause("r1"))
      .then(takeover("r2"))
      .then(storeFrom("r1"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeFrom("r2"))
      .then(all { wire.exists(x => x.stage == "rest"), nondet x = wire.filter(y => y.stage == "rest").oneOf() storeRest(x) })
      .expect(not(NoRepeat))

  // N9: r1 passes s2's list and writes s2's row; its copy of u3 for s2 waits at a hub server when its answer times out,
  // and the header read finds nothing. P closes, the copy lands, r1's connection ends, and on the next one r1 judges
  // u3 anew and skips it for s2. With the follower stopped at the header read, s2's number never covers the copy.
  run followerStopsAtReadTest =
    initProfile("lateCopy")
      .then(publish("A")).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(writeRow("r1", "s2"))
      .then(handle("r1", "s2", false)).then(pushAny)
      .then(resolve("r1", "s2"))
      .then(close)
      .then(tick(STALL)).then(storeAny)
      .then(tick(LIFE)).then(r1Again).then(readList("r1", false))
      .then(handle("r1", "s2", false))
      .expect(not(NumberCurrent))

  // W1: the read service judges u3 for s2 before the closing and pauses; after P counts as private it sends the old
  // answer on its next connection.
  run oldAnswerOnNewConnTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(qJudge("s2", 1)).then(qPause)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .then(qResume).then(qConnect(false)).then(sendAny).then(deliverAny)
      .expect(not(LiveSecrecy))

  // W2: r1 judged u3 for s2 before the closing; just before its connection ends it sends the copy, and the hub server
  // stands still for 240 s. With a wait of the connection's life plus the stale leader's time, the empty write comes
  // first.
  run waitWithoutMarginTest =
    initProfile("lateCopy")
      .then(s2GetsU3)
      .then(close)
      .then(tick(STALL)).then(tick(STALL)).then(tick(MIN))
      .then(pushAny)
      .then(tick(MIN)).then(r1Again).then(tick(LEADER))
      .then(barrier("r1"))
      .then(storeAny)
      .expect(not(LateCopySecrecy))

  // W3: the read service serves on a connection without an end; it judges u3 for s2 before the closing, pauses, and
  // sends after P counts as private.
  run endlessConnectionTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(tick(LIFE)).then(qConnect(true)).then(qRead(false)).then(qJudge("s2", 1)).then(qPause)
      .then(close)
      .then(tick(FULL_WAIT)).then(r1Again)
      .then(barrier("r1"))
      .then(qResume).then(sendAny).then(deliverAny)
      .expect(not(LiveSecrecy))

  // W5: a stream without quorum takes r1's copy of u3 for s2; with no empty write at the end of the wait, P counts as
  // private while the copy waits, and the stream stores it after.
  run noBarrierTest =
    initProfile("noQuorum")
      .then(s2GetsU3).then(pushAny).then(takeAny)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .then(storeAny)
      .expect(not(LateCopySecrecy))

  // W6: r1 judged u3 for s2 before the closing; its connection ends before the client sent the copy, and the client
  // sends it on the next connection after P counts as private.
  run clientResendTest =
    initProfile("lateCopy")
      .then(s2GetsU3)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .then(pushAny).then(storeAny)
      .expect(not(LateCopySecrecy))

  // W7 on fan-out's path: P closes at c = 105; 15 s later r1 reads the list from a leader without a quorum, which still
  // shows P public. r1's connection ends at 120 (c + 75 s), and r1 signs in on a hub server whose clock stepped back.
  // Keeping the old list on the new connection, r1 judges u3 for s2 at the list's 60th second and pauses. It sends the
  // copy in the closing connection's last 25 s, and the hub server holds it 395 s: it is stored at c + 1150 s. Its live
  // push is held 395 s at the leader, 395 s at s2's server and QUEUE in s2's queue: it reaches s2 50 s after the empty
  // write. (W7 on the read service's path no longer breaks: its text has one hold, and the wait now covers it with
  // room.)
  run newConnKeepsListTest =
    initProfile("lateCopy")
      .then(publish("A"))
      .then(tick(105)).then(close).then(tick(3)).then(readList("r1", true))
      .then(tick(MIN)).then(reconnectAt("r1", CLOCK)).then(readIds("r1"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pause("r1"))
      .then(tick(LIFE)).then(tick(MIN)).then(tick(4))
      .then(resume("r1")).then(pushAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6)).then(storeAny)
      .then(tick(HOLD)).then(forwardAny).then(tick(HOLD)).then(forwardAny)
      .then(r1Again).then(tick(QUEUE - 10)).then(barrier("r1"))
      .then(tick(10)).then(deliverAny)
      .expect(not(LiveSecrecy) and LateCopySecrecy)

  // The latest late copy on fan-out's path: P closes at c = c0; at minute 10 r1 signs in on a hub server whose clock
  // stepped back and reads the list from a leader without a quorum (P public while 120 - c0 < LEADER). It judges u3
  // for s2, pauses, and sends the copy at the last moment of the closing connection; the hub server holds it 395 s.
  action latestCopyAt(c0: int): bool =
    initProfile("lateCopy")
      .then(publish("A"))
      .then(tick(c0)).then(close).then(tick(LIFE - c0))
      .then(reconnectAt("r1", CLOCK)).then(readIds("r1")).then(readList("r1", true))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pause("r1"))
      .then(tick(LIFE)).then(tick(MIN)).then(tick(CLOSING))
      .then(resume("r1")).then(pushAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6))
  // The same on the read service's send path.
  action latestTextAt(c0: int): bool =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(tick(c0)).then(close).then(tick(LIFE - c0))
      .then(qConnectAt(false, CLOCK)).then(qRead(true)).then(qJudge("s2", 1)).then(qPause)
      .then(tick(LIFE)).then(tick(MIN)).then(tick(CLOSING))
      .then(qResume).then(sendAny)
      .then(tick(1)).then(r1Again)
      .then(tick(STALL)).then(tick(MIN)).then(tick(MIN)).then(tick(6))
  // The stale read at c + 15 s, the last 5 s step before 20 s.
  action latestCopy = latestCopyAt(117)
  action latestText = latestTextAt(117)

  // W9: with a wait 5 s short of the store's sum, the empty write comes at c + 1095 s, and the latest late copy is
  // stored after it; the latest late text reaches its session after it.
  run marginShortTest = latestCopy.then(barrier("r1")).then(storeAny).expect(not(LateCopySecrecy))
  run marginShortReadTest = latestText.then(barrier("r1")).then(deliverAny).expect(not(LiveSecrecy))

  // The live push of the copy just stored, held at each hop to its limit: 395 s at the stream's leader, 395 s at the
  // session's server, then QUEUE in its queue for a session that reads slowly; r1 is on a new connection by then.
  action pushHeldToTheEnd = tick(HOLD).then(forwardAny).then(tick(HOLD)).then(forwardAny).then(r1Again).then(tick(QUEUE))

  // W10: with a wait 5 s short of the landing's sum, the empty write comes while the latest live push of
  // the latest late copy still waits in the slow session's queue.
  run liveShortTest = latestCopy.then(storeAny).then(pushHeldToTheEnd).then(barrier("r1")).then(deliverAny)
    .expect(not(LiveSecrecy) and LateCopySecrecy)

  // V3, the stale read up to and including 20 s: the latest late copy is stored at c + 1100 s, and its latest live
  // push reaches the session in the same step as the empty write, with nothing to order them. (On the read service's
  // path the latest text arrives at c + 1100 s, long before the empty write.)
  run staleAtTwentyTest = latestCopyAt(116).then(storeAny).then(pushHeldToTheEnd).then(barrier("r1")).then(deliverAny)
    .expect(not(LiveSecrecy))

  // Fault 4: r1 writes s1's row after its list and before its copies, and r2 writes it after its takeover, so no
  // missing-row gap comes between the late copy and r2's write. r1 copies u3 for s1 and pauses with its copy of u4 in
  // flight; r2 takes over (its tail read raises s1's number to u3's copy), and r1's late copy of u4 lands. A restore of
  // the log keeps only the lists, and u5 takes sequence 3 of the new log. r2's write of u5 is refused by the copy of
  // u4, whose sequence 4 is compared without the log's identity, so u5 counts as there already.
  run numberWithoutLogTest =
    initProfile("logRestore")
      .then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(writeRow("r1", "s1")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s1", false)).then(pushAny).then(pause("r1"))
      .then(takeover("r2")).then(writeRow("r2", "s1")).then(storeAny)
      .then(logRestore(2))
      .then(reconnect("r2")).then(readIds("r2"))
      .then(publish("B"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny).then(check("r2", "s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(not(AtLeastOnce))

  // Fault 2: r1 copies u3 for s2 while P is public and pauses with the copy in flight. P closes; r2 takes over, skips
  // u3 for s2, s2's rights get a new hash, and r2 writes u5 under the new name on condition 0. r1's late copy lands
  // under the old name first; with the condition on the exact subject, r2's copy is stored too and names no copy before.
  run exactSubjectTest =
    initProfile("rights")
      .then(s2GetsU3).then(pushAny).then(pause("r1"))
      .then(close)
      .then(takeover("r2")).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(rehash("s2")).then(publish("B"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(storeAny)
      .then(pushAny).then(storeAny)
      .expect(not(ChainIntact))

  // s1's and s2's only copies end by age with their message; u6 comes, and r1's write of u6 for s1 is refused naming 0,
  // below r1's number 1.
  action agedOutU6 =
    initProfile("agedOut")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(rewrite("s1")).then(rewrite("s2"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(wk("r1"))
      .then(expire).then(expire).then(expire).then(expireCopy).then(expireCopy)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)

  // N3: r1 takes the empty mailbox for damage: it writes again on its own number, and is refused each time.
  run emptyAsDamageTest =
    agedOutU6.then(check("r1", "s1"))
      .then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1"))
      .expect(not(MailGoesOn))

  // Fault 3: a refusal counted as done drops u6 for s1, and then for s2; the slice's place passes u6.
  run refusalDoneTest =
    agedOutU6
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(not(AtLeastOnce))

  // N1, which leaves rule B out too: r1 stores u3 for s2 while P is public and pauses before its keys. r2 takes over;
  // with no tail read and no comparison its number for s2 stays 0, and its follower starts above the copy. r2 passes
  // s2's list and writes s2's row (NumberCurrent leaves out a row still to be written). P closes; r2 passes u3 for s2,
  // and no later write covers the copy once the follower has stopped.
  run noTailReadTest =
    initProfile("takeoverClose")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(close).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(writeRow("r2", "s2"))
      .then(handle("r2", "s2", false))
      .then(tick(LIFE)).then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
      .expect(not(NumberCurrent))

  // N2: r1 sends u3 for s2 while P is public and pauses; a hub server holds the copy. r2 takes over, passes s2's list
  // and writes s2's row, and its follower stops after 5 s; the copy lands 4 minutes later. P closes, r2 passes u3 for
  // s2, and no write covers the copy.
  run shortFollowTest =
    initProfile("takeoverClose")
      .then(s2GetsU3).then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(writeRow("r2", "s2"))
      .then(tick(STALL)).then(storeAny)
      .then(close).then(readList("r2", false))
      .then(handle("r2", "s2", false))
      .then(tick(LIFE)).then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
      .expect(not(NumberCurrent))

  // N7: r1 passes s2's list and writes s2's row; its copy of u3 for s2 leaves near the end of its connection, and a
  // hub server holds it past that end. On the next connection r1 forgets the lost answer instead of resolving it: no
  // header read, and no follower until the margin has passed. P closes, r1 judges u3 anew and skips it for s2; the
  // copy lands, and s2's number never covers it.
  run resendOnlyTest =
    initProfile("lateCopy")
      .then(publish("A")).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(writeRow("r1", "s2"))
      .then(tick(LIFE - STALL)).then(readList("r1", false)).then(handle("r1", "s2", false)).then(pushAny)
      .then(tick(STALL)).then(r1Again).then(close).then(readList("r1", false))
      .then(handle("r1", "s2", false))
      .then(tick(4)).then(storeAny)
      .expect(not(NumberCurrent))

  // r1 stores u3 for s1 and pauses before its keys; r2 takes over.
  action copyBeforeKeys =
    initProfile("twoOwners")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))

  // N6: r2's tail read raises s1's number to the copy, but without the copy's message r2 does not skip u3 and stores
  // it again.
  run tailNoMarkTest = copyBeforeKeys.then(pushAny).then(storeAny).expect(not(NoRepeat))

  // T7, in mode "batch", whose keys write alone has the owner key's condition that T7 leaves out: r1 copies u3 for both
  // sessions and pauses before its keys. r2 takes over, copies u4 and writes its keys and place. r1 resumes and writes
  // its old keys and place late; without the owner key's condition they are stored, and s1's number in envoy_fanout
  // falls below its newest copy for good.
  run lateKeysTest =
    initProfile("twoOwners")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(publish("B"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(followTail("r2")).then(wk("r2"))
      .then(resume("r1")).then(wk("r1"))
      .then(tick(LIFE)).then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2"))
      .expect(not(NumberCurrent))

  // T5: s2 is away; its last list (at 2) ends by its age once the stored place (4) has passed it, while u4 (at 5),
  // which s2 followed when the log stored it, has no copy for s2 yet. r1 pauses, and r2 takes over at place 4: no list
  // of s2 counted there.
  action listEnded =
    initProfile("listEnds")
      .then(publish("B")).then(rewrite("s1")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false))
      .then(wk("r1"))
      .then(expire).then(expire)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s1", false))
      .then(wk("r2"))
  // Without the gap, r2 passes u4 for s2 silently.
  run listEndedTest = listEnded.expect(not(AtLeastOnce))

  // r1 sends u3 for s1 and pauses; r2 takes over and sends u3 for s1 too. r1's late copy lands first, and r2's write is
  // refused naming it. The mailbox stream's leader then changes to a server that has not applied that copy yet.
  action refusedThenLag =
    initProfile("leaderLag")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(pushAny)
      .then(storeFrom("r1")).then(storeFrom("r2"))
      .then(leaderLag)

  // G1: the read of the copy that the refusal named finds nothing at a leader that lags; taken at once for damage, the
  // number becomes r2's condition without its message, and r2 stores u3 a second time (dispatch://INFRA-7053/comment/
  // f179a6a2, "goes on behind it without knowing its message, and can store a copy twice").
  run notThereAsDamageTest =
    refusedThenLag
      .then(check("r2", "s1")).then(catchUp)
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .expect(not(NoRepeat))

  // r1 stores u3 for s1 at 1 and pauses before its keys; u4 comes, and s1's copies up to 1 lie in a block whose index
  // cannot be loaded. Upstream NATS refuses r1's write of u4 naming 0; the hub's build refuses it with an error.
  action indexLostU4 =
    initProfile("unloadable")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(loseIndex("s1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)

  // G0, a variant of the model, not of the form: if a read by number could load a copy whose index block cannot be
  // loaded, step 4 would read r1's own copy 1, take the refusal for a lag and append on its own number again, refused
  // each time.
  run noIndexReadableTest =
    indexLostU4.then(check("r1", "s1"))
      .then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1")).then(again("r1", "s1"))
      .expect(not(MailGoesOn))

  // N4': r2 takes over before r1's late copy of u3 for s1 lands; the copy's body then cannot be read. r2's write is
  // refused naming that copy's number, above r2's own; r2 takes 0 as its condition, and is refused each time.
  run zeroOnNamedTest =
    initProfile("unloadable")
      .then(publish("B"))
      .then(takeover("r2"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(damage("s1"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny).then(check("r2", "s1"))
      .then(again("r2", "s1")).then(again("r2", "s1")).then(again("r2", "s1")).then(again("r2", "s1"))
      .expect(not(MailGoesOn))

  // L1: the slice is behind when s1's list is written again, and the older list ages out. r2 takes over at place 0,
  // counts the list written again from its own number, finds no list of s1 before u3, and passes u3, which s1 followed
  // when the log stored it.
  run listNotKeptTest =
    initProfile("behindList")
      .then(publish("B")).then(rewrite("s1"))
      .then(expire)
      .then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false))
      .then(wk("r2"))
      .expect(not(AtLeastOnce))

  // F1: the stream is full when r1's copy of u3 for s1 arrives. Taken as refused for good, the copy is passed; once
  // room returns, s2's copy is stored and the slice's place passes u3, which s1 does not hold.
  run fullForGoodTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny)
      .then(fill).then(storeAny)
      .then(room)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(not(AtLeastOnce))

  // Runs of the form itself that reach a case which the random search did not reach; each must pass on the form.
  // LiveSecrecy and LateCopySecrecy belong to the privacy part that module wayAWritten replaced.
  val allHold: bool = AtLeastOnce and Order and NoRepeat and NumberCurrent and
    ChainIntact and MailGoesOn and BatchWithoutHole and WalkBackComplete and NoGapForStoredMessage and GapEntryFirst
    and ServiceGapFirst and RecordKeepsGap and GapOnce and GapNotForLoss

  // ReadPause's case: the read service judged u3 for s2 before the closing and is paused with it after P counts as
  // private; it cannot send it on a later connection.
  run readPausedCaseTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(qJudge("s2", 1)).then(qPause)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .expect(readPausedSeen and allHold)

  // The wait leaves nothing spare: the latest late copy is stored at c + 1095 s, and its live push, held to the end
  // of each hop, reaches s2 5 s before the empty write. The 5 s are the step's rounding of "less than 20 s" for the
  // stale leader's read.
  run latestCopyCaseTest =
    latestCopy.then(storeAny).then(pushHeldToTheEnd).then(deliverAny).then(tick(1)).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT
        and mbox.copies.exists(c => c.st == priv.closedAt + STORE_WAIT - 1))
  // The read service's latest late text reaches its session at c + 1095 s, long before the empty write.
  run latestTextCaseTest =
    latestText.then(deliverAny).then(tick(FULL_WAIT - STORE_WAIT + 1)).then(r1Again).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT)

  // A2, today's build (fault W11, the wait of 1,100 s): the latest late copy is stored 5 s before the empty write, and
  // its live push reaches s2 after P counts as private.
  run livePushLateFinding =
    latestCopy.then(storeAny).then(tick(1)).then(barrier("r1")).then(forwardAny).then(forwardAny).then(deliverAny)
      .expect(not(LiveSecrecy) and LateCopySecrecy)
  // The latest such delivery under today's build: the live push held to the end of each hop reaches s2 5 s before
  // the landing's sum, 785 s + QUEUE after the empty write.
  run livePushLatestFinding =
    latestCopy.then(storeAny).then(tick(1)).then(barrier("r1")).then(tick(HOLD - 1)).then(forwardAny)
      .then(tick(HOLD)).then(forwardAny).then(tick(QUEUE)).then(deliverAny)
      .expect(not(LiveSecrecy) and env.now == priv.closedAt + FULL_WAIT - 1)
  // One step later the slow session's queue holds it no longer: no later live push of that copy exists.
  run livePushBoundFinding =
    latestCopy.then(storeAny).then(tick(1)).then(barrier("r1")).then(tick(HOLD - 1)).then(forwardAny)
      .then(tick(HOLD)).then(forwardAny).then(tick(QUEUE + 1))
      .expect(rd.texts.filter(x => x.src == "live") == Set() and LiveSecrecy)

  // AgedOut's case: r1 appends u6 for s1 on condition 0 naming its own number.
  run agedOutCaseTest =
    agedOutU6.then(check("r1", "s1"))
      .then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(agedOutSeen and allHold)

  // A copy stored before its keys: r2 skips u3 for s1 by the copy's message, which its tail read found, copies u3 for
  // s2, and writes the keys.
  run copyBeforeKeysCaseTest =
    copyBeforeKeys
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(allHold and copiesOf("s1").size() == 1 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)

  // The upper row at a leader that lags: the copy is not there yet, so r2 asks again; once the leader has caught up, the
  // copy is r1's late copy of u3, and u3 counts as stored.
  run leaderLagCaseTest =
    refusedThenLag
      .then(check("r2", "s1")).then(catchUp).then(check("r2", "s1"))
      .expect(lagReadSeen == false and allHold and copiesOf("s1").size() == 1 and nodes.get("r2").pend.get("s1").st == "idle")

  // The lag row: r2's follower read r1's late copy of u3 from a server ahead of the leader. The leader changes to one
  // that lags, and refuses r2's write of u4 naming 0 from its own view. r2's own copy is not there yet; once it is, it
  // is s1's copy of u3: a lag, and r2 appends again on its own number.
  run lagRowCaseTest =
    initProfile("leaderLag")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1")).then(takeover("r2"))
      .then(storeAny).then(followTail("r2"))
      .then(leaderLag)
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(check("r2", "s1")).then(catchUp).then(check("r2", "s1"))
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .expect(allHold and copiesOf("s1").size() == 2 and ghost.alerts == 0)

  // The hub's build answers an error for an index that cannot be loaded: r1's write of u4 waits, with its condition,
  // until the index is repaired, and is then stored after copy 1.
  run lostIndexCaseTest =
    indexLostU4.then(repair).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .expect(allHold and copiesOf("s1").size() == 2 and ghost.alerts == 0)

  // The reader's order (A4): r1 stores u3 for s1, its answer is lost, and it pauses; r2 takes over (its tail read finds
  // copy 1) and stores u4 at 2, naming 1. Then s1's copies lie in a block whose index cannot be loaded. r1 resumes; its
  // header read cannot load copies 1 and 2, so it sends u3 again on condition 0.
  action resendOverLostIndex =
    initProfile("unloadable")
      .then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(all { wire.exists(w => w.stage == "hub"), nondet w = wire.filter(x => x.stage == "hub").oneOf() storeApply(w, false, false, false) })
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(loseIndex("s1"))
      .then(resume("r1")).then(resolve("r1", "s1"))
      .then(resend("r1", "s1")).then(pushAny).then(storeAny)
  // U1, upstream's answer 0: the resend is stored at 3 naming 0, and a walk back from s1's newest copy never reaches
  // u4's copy.
  run resendOverLostIndexTest = resendOverLostIndex.expect(not(WalkBackComplete))
  // The hub's build refuses the resend with an error, and it waits with its condition.
  run resendOverLostIndexCaseTest =
    resendOverLostIndex.expect(allHold and copiesOf("s1").size() == 2 and nodes.get("r1").pend.get("s1").st == "retry")

  // T5's rule: r2 finds no list of s2 that counted at place 4 and gives s2 a gap from there; u4 is told as missing.
  run listEndedCaseTest = listEnded.expect(allHold and ghost.gaps.exists(g => g._1 == "s2") and bkt.pseq == 5)

  // T2 (item 9): r1 copies u3 for both sessions and writes its keys; the mailbox stream then comes back after a lost
  // quorum from a server that has none of those copies, the bucket with it. r1 signs in again and reads the identities.
  action quorumReturn =
    initProfile("mboxRestore")
      .then(takeBackup).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .then(mboxRestore).then(reconnect("r1")).then(readIds("r1"))
  // Under the new identity r1 goes back to the restored keys and place, and copies u3 again.
  run quorumReturnCaseTest =
    quorumReturn
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1 and bkt.pseq == 3)
  // Fault T2: under the same identity r1 goes on from memory and writes its place past u3, whose copies are gone.
  run sameIdentityTest = quorumReturn.then(wk("r1")).expect(not(AtLeastOnce))

  // Item 10: u3 cannot be read for a while. r1 stops at it for both sessions; once it can read it, it copies it.
  action badU3 =
    initProfile("badEntry").then(publish("B")).then(unreadable(3))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
  run unreadableStopCaseTest = badU3.then(wk("r1")).expect(badEntrySeen and allHold and bkt.pseq == 2)
  run unreadableCaseTest =
    badU3.then(wk("r1")).then(readable)
      .then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny)
      .then(wk("r1"))
      .expect(allHold and bkt.pseq == 3 and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1)
  // Fault E1 passes the message that it cannot read: the place passes u3, which neither session holds.
  run passUnreadableTest =
    badU3.then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(wk("r1")).expect(not(AtLeastOnce))

  // Rights' case: s2's copies under two hashes, r1's late copy under the old one and r2's under the new one.
  run rightsCaseTest =
    initProfile("rights")
      .then(s2GetsU3).then(pushAny).then(pause("r1"))
      .then(close)
      .then(takeover("r2")).then(readList("r2", false))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(rehash("s2")).then(publish("B"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(storeAny)
      .then(pushAny).then(storeAny).then(check("r2", "s2"))
      .then(resend("r2", "s2")).then(pushAny).then(storeAny)
      .expect(rightsChangeSeen and allHold)

  // The full stream: r1's copy of u3 for s1 is refused while the stream is full and waits; r1 pauses and r2 takes over
  // while the stream is still full. r2's copy is refused too, and is stored once room returns.
  run fullWaitsCaseTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny)
      .then(fill).then(storeAny)
      .then(pause("r1")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
      .then(pushAny).then(storeAny)
      .then(room)
      .then(resend("r2", "s1")).then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny)
      .then(wk("r2"))
      .expect(bkt.pseq == 3 and copiesOf("s1").size() == 1 and allHold)

  // allMeet's case: after a restore of the mailbox stream r1 writes u4 for s1 and pauses with it in flight; the stream
  // fills, and r2 takes over: two owners, a full stream and a restore at once.
  run allMeetCaseTest =
    initProfile("allMeet")
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(takeBackup)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
      .then(mboxRestore)
      .then(r1Again)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(pause("r1"))
      .then(fill)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .expect(allMeetSeen and allHold)

  // The modes "single" and "single-own" (INFRA-6722's e9d01e5b: single writes in both stores): the copy, then the
  // session's row, then m within its three bounds (`mPos`), then the place, each its own write, and a stop between any
  // two. The next owner must find and handle each such state: no copy lost, none stored twice, no place past a copy or
  // a row that is not stored. These runs end in "Single" and run only in those modes (`./run-wa.sh single`); each case
  // run (`...CaseSingle`) must pass in both, and each fault's run (`...FaultSingle`) passes on its copy and fails on
  // the mode itself.
  action finish(r: str): bool = rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r)).then(placeOr(r))
  // Long enough for the new owner's tail follower to stop, on a new connection: then NumberCurrent applies.
  action settle(r: str): bool = tick(LIFE).then(tick(LIFE)).then(reconnect(r)).then(readIds(r))
  val allDone: bool = allHold and not(takeoverUnderWay) and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 1
    and bkt.pseq == 3 and bkt.keys.get("s1").num == 1 and bkt.keys.get("s2").num == 2
  // r1 has stored u3 for s1 (number 1) and for s2 (number 2), and nothing of its state in envoy_fanout.
  action copiedIn(p: str): bool =
    initProfile(p)
      .then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
  action copied: bool = copiedIn("twoOwners")
  // After a restore of the log the next owner copies again what the restored log holds (the repeat allowed under a
  // new log identity), so runs with a restore check every property but NoRepeat.
  val allButRepeat: bool = AtLeastOnce and Order and NumberCurrent and ChainIntact and MailGoesOn and BatchWithoutHole
    and WalkBackComplete
  action storeLost = all {
    wire.exists(w => w.stage != "client"),
    nondet w = wire.filter(x => x.stage != "client").oneOf() storeApply(w, false, false, false),
  }
  action r2Takes: bool = pause("r1").then(takeover("r2"))
  // r2 skips u3 for s by the copy's message, which its key names.
  action r2Skips(s: str): bool = handle("r2", s, false).then(handle("r2", s, false)).then(handle("r2", s, false))
  // A stop after the copies, before any row.
  run stopAfterCopiesCaseSingle =
    copied.then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)
  // A stop after s1's row.
  run stopAfterOneRowCaseSingle =
    copied.then(writeRow("r1", "s1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2"))
      .then(settle("r2")).expect(allDone)
  // A stop after both rows, before m.
  run stopAfterRowsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // A stop after the rows and m, before the place.
  run stopBeforePlaceCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(r2Takes)
      .then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2")).then(settle("r2")).expect(allDone)
  // m lies just below the lowest copy whose row waits: after s1's row alone, m = 1, below s2's copy (2); r2's tail
  // read from 2 finds s2's copy.
  run mBelowWaitingCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone and bkt.m == 2)
  // r2 copies u3 for s again under the restored log's identity.
  action r2Copies(s: str): bool =
    handle("r2", s, false).then(handle("r2", s, false)).then(handle("r2", s, false)).then(pushAny).then(storeAny)
  // m below s2's waiting copy, then a restore of the log and a takeover: r2's tail read finds s2's copy, and r2 copies
  // u3 again for both under the new identity. s2's row, never written, is lost with the bucket's first place (R2 (1)),
  // so r2 writes s2's missing-row gap before its copy. The gap takes a number of its own: m reaches 5, the newest.
  run mRestoreCaseSingle =
    copiedIn("singleCases").then(writeRow("r1", "s1")).then(writeM("r1")).then(logRestore(3)).then(reconnect("r2"))
      .then(readIds("r2")).then(takeover("r2")).then(r2Copies("s1"))
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(missingRowGap("r2", "s2"))
      .then(handle("r2", "s2", false)).then(pushAny).then(storeAny).then(followTail("r2"))
      .then(finish("r2"))
      .then(settle("r2")).expect(allButRepeat and bkt.m == 5 and bkt.pseq == 3)
  // Fault SW4: m above the waiting rows. r2's tail read starts above both copies; with the log unchanged its
  // comparison with the mailbox at its first write of each session (rule B) finds them, and it loses nothing.
  run mBeforeRowsFaultSingle =
    copied.then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2")).then(finish("r2"))
      .then(settle("r2")).expect(allDone)
  // m between the rows: under SW4 it covers s2's copy too, on the form it stops below it. Rule B finds s2's copy
  // either way, so this order is a case run in both.
  run mBetweenRowsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeM("r1")).then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // Fault SW4 with a restore of the log (the simulation's trace, out/wa-single-base-LogRestore.trace.txt): m covers
  // both copies, the log comes back under a new identity, and r2 takes over. Its follower ends with both numbers
  // behind their copies, which name the old identity.
  action restoredAfterM: bool =
    copiedIn("singleCases").then(writeM("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2"))
  run mBeforeRestoreFaultSingle = restoredAfterM.then(settle("r2")).expect(not(NumberCurrent))
  // The same, with r2 going on through the restored log. Neither row was written, and the bucket's place names the
  // earlier log identity, so each row was lost (R2 (1)): r2 writes each session's missing-row gap, then copies u3 again
  // as the form does after a restore. Each gap comes when r2 meets the session's own list, and takes a number of its
  // own: m reaches 6, the newest.
  run mBeforeRestoreGoesOnFaultSingle =
    restoredAfterM
      .then(handle("r2", "s1", false)).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(missingRowGap("r2", "s2"))
      .then(handle("r2", "s2", false)).then(pushAny).then(storeAny)
      .then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allButRepeat and bkt.m == 6 and bkt.pseq == 3)
  // A stop after the place: r2 starts above u3.
  run stopAfterPlaceCaseSingle =
    copied.then(finish("r1")).then(r2Takes).then(finish("r2")).then(settle("r2")).expect(allDone)
  // The place waits for every row: with s2's row not stored it stays at 0; after it, it passes u3.
  run placeWaitsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(mOr("r1")).expect(allHold and placePos(nodes.get("r1")) == 0)
  run placeAfterRowsCaseSingle =
    copied.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writePlace("r1")).expect(allHold and bkt.pseq == 3)
  // A late row of the former owner, before r2 writes that row: on the owner condition it is refused and r1 stops; on
  // its own key's revision it is stored (the same number), and r2's write of that row is refused and finds it.
  run lateRowCaseSingle =
    copied.then(r2Takes).then(resume("r1")).then(writeRow("r1", "s1")).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(finish("r2")).then(settle("r2")).expect(allDone)
  // r2 copies u4 for s1 (number 3), its follower reads that copy, and r2 writes its state; r1's late row for s1
  // (number 1) comes after it.
  action lateRowAfter: bool =
    copied.then(r2Takes).then(r2Skips("s1")).then(r2Skips("s2"))
      .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(followTail("r2"))
      .then(finish("r2")).then(resume("r1")).then(writeRow("r1", "s1"))
  // Refused in both modes: on the owner key, and on its own key, which r2 wrote.
  run lateRowAfterCaseSingle =
    lateRowAfter.then(settle("r2")).expect(allHold and not(takeoverUnderWay) and bkt.keys.get("s1").num == 3)
  // Fault SW2: the late row has no condition and lowers s1's number below its newest copy.
  run rowNoConditionFaultSingle = lateRowAfter.then(settle("r2")).expect(not(NumberCurrent))
  // Fault SW1: the place passes u3 while s2's row is not stored. m waits for that row, so r2's tail read from m finds
  // s2's copy and raises its number: nothing is lost, and no property breaks. s2's row, never written, lies below the
  // place (R2 (1)), so r2 first writes s2's missing-row gap, which takes number 3, and its follower reads it.
  run placeBeforeRowFaultSingle =
    copied.then(writeRow("r1", "s1")).then(writePlace("r1")).then(r2Takes).then(missingRowGap("r2", "s2"))
      .then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allHold and not(takeoverUnderWay) and copiesOf("s1").size() == 1 and copiesOf("s2").size() == 2
        and bkt.pseq == 3 and bkt.keys.get("s1").num == 1 and bkt.keys.get("s2").num == 3)
  // Fault SW3: a former owner's place with no owner condition. r1 has stored u3 for s1 alone, so its place is 0;
  // after r2 has written its place (3), r1's write moves it back to 0. Nothing is lost: a next owner handles u3 again.
  run placeNoOwnerFaultSingle =
    initProfile("twoOwners").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
      .then(r2Takes).then(r2Skips("s1")).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(handle("r2", "s2", false)).then(pushAny).then(storeAny).then(finish("r2"))
      .then(resume("r1")).then(writePlace("r1"))
      .expect(allHold and bkt.pseq == 0 and nodes.get("r1").role == "owner")
  // r1's copy of u3 for s1 is stored and its answer lost; r1 then copies u3 for s2 (number 2), hears that answer and
  // writes s2's row.
  action unansweredFirstIn(p: str): bool =
    initProfile(p).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeLost)
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny).then(writeRow("r1", "s2"))
  action unansweredFirst: bool = unansweredFirstIn("singleCases")
  // m stays at 0, the number that r1 knew when it sent s1's write; once the write is settled, m reaches 2.
  run mNoAnswerCaseSingle = unansweredFirst.then(mOr("r1")).expect(allHold and bkt.m == 0)
  run mNoAnswerSettledCaseSingle =
    unansweredFirst.then(resolve("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny)
      .then(check("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1 and bkt.pseq == 3)
  // With m at 0, a restore of the log and a takeover: r2's tail read finds both copies. s1's row, never written, is
  // lost with the bucket's first place (R2 (1)), so r2 writes s1's missing-row gap before its copy. The gap takes a
  // number of its own: m reaches 5, the newest.
  run noAnswerRestoreCaseSingle =
    unansweredFirst.then(mOr("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
      .then(handle("r2", "s1", false)).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
      .then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
      .then(r2Copies("s2")).then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allButRepeat and bkt.m == 5)
  // Fault SW5: m passes the copy without an answer (2). After a restore of the log and a takeover, r2's tail read
  // starts at 3, and s1's number stays behind its copy, which names the old identity. The place cannot pass u3
  // instead: s1's place stays at u3 while its write waits.
  run noAnswerRestoreFaultSingle =
    unansweredFirst.then(writeM("r1")).then(logRestore(3)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2")).then(settle("r2")).expect(not(NumberCurrent))

  // r1's write of u3 for s1 is at a hub server when r2 takes over (its tail read finds nothing), and lands as a late
  // copy (number 1). r2 copies u3 for s2 (number 2), hears that answer and writes s2's row; its follower has not read
  // the late copy yet.
  action lateCopyAfterTakeoverIn(p: str): bool =
    initProfile(p).then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(r2Takes).then(storeAny)
      .then(handle("r2", "s2", false)).then(handle("r2", "s2", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny).then(writeRow("r2", "s2"))
  action lateCopyAfterTakeover: bool = lateCopyAfterTakeoverIn("singleCases")
  // m stays at 0 until the follower has read the late copy; then s1's row and m = 2.
  run lateCopyTailCaseSingle = lateCopyAfterTakeover.then(mOr("r2")).expect(allHold and bkt.m == 0)
  run lateCopyReadCaseSingle =
    lateCopyAfterTakeover.then(followTail("r2")).then(finish("r2")).then(settle("r2"))
      .expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 1)
  // Fault SW6: m passes the follower's read (2), then a second takeover by r1 after a restore of the log: r1's tail
  // read starts at 3, and s1's number stays behind the late copy, which names the old identity.
  action secondTakeover: bool =
    pause("r2").then(resume("r1")).then(tick(LIFE)).then(reconnect("r1")).then(readIds("r1")).then(takeover("r1"))
  run lateCopyRestoreFaultSingle =
    lateCopyAfterTakeover.then(writeM("r2")).then(pause("r2")).then(resume("r1")).then(logRestore(3))
      .then(reconnect("r1")).then(readIds("r1")).then(takeover("r1")).then(settle("r1")).expect(not(NumberCurrent))
  // SW6 without the restore: r1's place for s1 is still before u3, so it meets u3 again and NumberCurrent holds.
  run lateCopyNoRestoreFaultSingle = lateCopyAfterTakeover.then(writeM("r2")).then(secondTakeover).then(settle("r1"))
    .expect(allHold)

  // The ended session (INFRA-8632 1403a1ce, draft v81): after u3's copies and rows, r1 stores u4 for s1 (number 3),
  // s1 ends and its row is deleted, r1 stores u4 for s2 (number 4) and its row; m stays below s1's waiting copy.
  action endedBetween: bool =
    copiedIn("singleCases").then(finish("r1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
      .then(sessionEnds("s1"))
      .then(handle("r1", "s2", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s2")).then(mOr("r1"))
  run endedWaitsCaseSingle = endedBetween.expect(allHold and bkt.m == 2 and bkt.keys.get("s1").num == 0)
  // r1 still stores s1's row (on "single-own" refused once by the delete, then written on it); m and the place reach
  // the last copy and the log's end.
  run endedSessionCaseSingle =
    endedBetween.then(rowOr("r1", "s1")).then(rowOr("r1", "s1")).then(finish("r1"))
      .expect(allHold and bkt.m == 4 and bkt.pseq == 4 and bkt.keys.get("s1").num == 3 and bkt.keys.get("s2").num == 4)

  // The sign that the log has lost its end (draft v81 line 204, v87 point 2), with profile "cutCases": the log loses
  // u3 (number 3) with no server saying so, and the next message takes number 3. These runs start with "cut"; those
  // ending in "Test" run in every mode, those ending in "Single" in the single modes (`./run-wa.sh lostendruns`). Each
  // case run must pass on the form; each fault's run passes on its copy and fails on the form.
  // r1 has stored u3's copies and nothing of its state; r2's tail read from m + 1 finds them, the log has no entry 3,
  // and r2 raises the sign. No slice copies anything more.
  run cutCopiesCaseTest =
    copiedIn("cutCases").then(logCut(2)).then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)
  // r2 skips u4, now number 3, for both sessions by the copies' message, which names number 3, and writes its state.
  action cutSkipped(r: str): bool =
    publish("B").then(skips(r, "s1")).then(skips(r, "s2")).then(wk(r))
  action skips(r: str, s: str): bool = handle(r, s, false).then(handle(r, s, false)).then(handle(r, s, false))
  // r knows no copy for s: its write of u4 is refused, and the copy that the refusal names is u3's, at number 3.
  action finds(r: str, s: str): bool = skips(r, s).then(pushAny).then(storeAny).then(check(r, s))
  // Fault LE1: without the look, r2 skips u4 for both sessions and its place passes number 3.
  run cutNoLookTest =
    copiedIn("cutCases").then(logCut(2)).then(r2Takes).then(cutSkipped("r2"))
      .expect(not(LostEndSigned) and not(AtLeastOnce))
  // After both rows, before m: the copies lie above m, and r2 raises the sign.
  run cutAfterRowsCaseSingle =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(logCut(2)).then(r2Takes)
      .expect(allHold and LostEndSigned and bkt.sign)
  // A stop after m, before the place: m covers both copies, so r2's tail read from 3 finds none; the place (0) is
  // below number 3, so the sign at the slice's place sees nothing either. m's record names u3 at number 3, where the
  // log has no entry, and r2 raises the sign.
  run cutAfterMCaseSingle =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(logCut(2))
      .then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)
  // Fault LE2, whose record never moves from its first, empty value, in that case: r2 sees no sign, skips u4 for both
  // sessions, and its place passes number 3.
  run cutAfterMStaleFaultSingle =
    copiedIn("cutCases").then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(logCut(2))
      .then(r2Takes).then(publish("B")).then(skips("r2", "s1")).then(skips("r2", "s2")).then(finish("r2"))
      .expect(not(LostEndSigned) and not(AtLeastOnce))
  // m held below the copies (bounds a, b and c of `mPos`): m stays below the copy, and the tail read finds it; with
  // faults SW4, SW5 and SW6 m passes the copy, and m's record names it. Either way the new owner raises the sign: these
  // runs pass on the form and on each of those faults' copies, which now break NumberCurrent only after a restore of
  // the log (`mBeforeRestoreFaultSingle` and the runs beside it).
  run cutMBeforeRowCaseSingle =
    copiedIn("cutCases").then(mOr("r1")).then(logCut(2)).then(r2Takes).expect(allHold and LostEndSigned and bkt.sign)
  run cutNoAnswerCaseSingle =
    unansweredFirstIn("cutCases").then(mOr("r1")).then(logCut(2)).then(r2Takes)
      .expect(allHold and LostEndSigned and bkt.sign)
  run cutLateCopyCaseSingle =
    lateCopyAfterTakeoverIn("cutCases").then(mOr("r2")).then(logCut(2)).then(secondTakeover)
      .expect(allHold and LostEndSigned and bkt.sign)
  // One session ahead of the other (every mode): r1 has stored u3 for s1 alone and written its state, so m (1) covers
  // that copy while the place stays below number 3, since s2 has not had u3. After the loss r2's tail read from 2
  // finds nothing; m's record names u3 at number 3, where the log has no entry, and r2 raises the sign.
  action oneCopiedState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(wk("r1")).then(logCut(2)).then(r2Takes)
  run cutOneSessionCaseTest = oneCopiedState.expect(allHold and LostEndSigned and bkt.sign)
  // Fault LE2: r2 sees no sign; it skips u4 (number 3) for s1, copies it for s2, and its place passes number 3. s1
  // never gets u4, and nobody is told.
  run cutOneSessionStaleFaultTest =
    oneCopiedState.then(publish("B")).then(skips("r2", "s1")).then(skips("r2", "s2")).then(pushAny).then(storeAny)
      .then(wk("r2")).expect(not(LostEndSigned) and not(AtLeastOnce))
  // A later copy (every mode): r1 has stored u3 for both sessions and its state, then u4 (number 4) for s1 alone and
  // its state again: m (3) covers u4's copy, the place stays at 3, and m's record moves from u3 to u4. The log loses
  // u4. r2's tail read from 4 finds nothing; the record names number 4, the log ends at 3, and r2 raises the sign.
  action laterCopyState: bool =
    copiedIn("cutCases").then(wk("r1"))
      .then(publish("B")).then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(wk("r1"))
      .then(logCut(3)).then(r2Takes)
  run cutLaterCopyCaseTest = laterCopyState.expect(allHold and LostEndSigned and bkt.sign)
  // Fault LE2: r2 sees no sign; it skips u5, now number 4, for s1 by s1's row and copies it for s2, and its place
  // passes number 4.
  run cutLaterCopyStaleFaultTest =
    laterCopyState.then(publish("B")).then(handle("r2", "s1", false)).then(handle("r2", "s2", false))
      .then(pushAny).then(storeAny).then(wk("r2")).expect(not(LostEndSigned) and not(AtLeastOnce))
  // The number reused before the takeover (every mode): r1 has stored u3 (number 3) for s1 alone and its state, so m
  // (1) covers that copy, its record names u3 at number 3, and the place stays at 0. The log loses u3, u4 takes number
  // 3, and r1, still the owner, copies u4 for s2 (copy 2) before r2 takes over. r2's tail read from 2 finds that copy,
  // whose message stands at number 3; the record names number 3 with u3's stored time, which is not the time of the
  // message there, and r2 raises the sign.
  action reusedCopyState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(wk("r1")).then(logCut(2)).then(publish("B"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny).then(r2Takes)
  run cutReusedCopyCaseTest = reusedCopyState.expect(allHold and LostEndSigned and bkt.sign)
  // Fault LE2: r2 sees no sign; it skips u4 for s1 by s1's row, which names number 3, and its place passes 3.
  run cutReusedCopyStaleFaultTest =
    reusedCopyState.then(skips("r2", "s1")).then(skips("r2", "s2")).then(wk("r2"))
      .expect(not(LostEndSigned) and not(AtLeastOnce))
  // Age (INFRA-8632 3d801431, point 1; every mode): r1 has stored u3 for both sessions and its state, so m's record
  // names u3 at number 3 and the place has passed it; both lists are written again (4 and 5). The slice stays quiet
  // for 72 hours; the log removes its first three entries by age (first number 4). r2 connects and takes over: the
  // look finds number 3 below the first number, and u3 72 hours old, so no sign may stand.
  action agedState: bool =
    copiedIn("cutCases").then(wk("r1")).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE))
      .then(ageLog).then(ageLog).then(ageLog)
      .then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
  run cutAgedOutCaseTest = agedState.expect(allHold and SignOnlyAfterLoss and not(bkt.sign))
  // Fault LE3, the table without the time: number 3 below the first number raises a sign, with no loss.
  run cutAgedSignFaultTest = agedState.expect(not(SignOnlyAfterLoss))
  // Two messages at one number (point 2; every mode): r1 stores u3 for s1 (copy 1, number 3) and writes nothing of its
  // state; the log loses u3, u4 takes number 3, and r1 stores u4 for s2 (copy 2). Its next write of m would pass two
  // copies with one number and two stored times: the sign is raised at once, and m stays at 0.
  action twoCopiesState: bool =
    initProfile("cutCases").then(publish("B"))
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(pushAny).then(storeAny).then(logCut(2)).then(publish("B"))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(pushAny).then(storeAny)
  // Up to the write of m: the batch, or the rows and then m.
  action toM(r: str): bool =
    if (MODE == "batch") writeKeys(r) else rowOr(r, "s1").then(rowOr(r, "s2")).then(mOr(r))
  run cutTwoCopiesCaseTest =
    twoCopiesState.then(toM("r1")).expect(allHold and SignOnlyAfterLoss and bkt.sign and bkt.m == 0)
  // Fault LE4: m moves to 2 and its record keeps u4's stored time at number 3. r1's own place then passes number 3,
  // and s1 never gets u4 (every mode; LostEndSigned does not see it, since no takeover came between).
  run cutTwoCopiesKeptFaultTest = twoCopiesState.then(wk("r1")).expect(not(AtLeastOnce))
  // LE4 with a stop between m and the place (single writes): r2's tail read from 3 finds nothing, the record names
  // u4 at number 3, which the log holds, so no sign; r2 skips u4 for s1 by s1's row, and its place passes 3.
  run cutTwoCopiesKeptFaultSingle =
    twoCopiesState.then(toM("r1")).then(r2Takes).then(skips("r2", "s1")).then(skips("r2", "s2")).then(finish("r2"))
      .expect(not(LostEndSigned))
  // A restore of the log (row 2 of INFRA-8632 81d4fa47; every mode): r1 has stored u3 for both sessions and its state,
  // so m's record names u3 at number 3 of log 1. The log is restored to number 2 under identity 2. r2 takes over: the
  // record and the copies name the earlier identity, so they count for nothing, and no sign stands.
  action restoredState: bool =
    copiedIn("cutCases").then(wk("r1")).then(logRestore(2)).then(reconnect("r2")).then(readIds("r2"))
      .then(takeover("r2"))
  run cutRestoreCaseTest = restoredState.expect(allButRepeat and SignOnlyAfterLoss and not(bkt.sign))
  // Fault LI1: the look counts the record's number 3, above the restored log's end, and raises a sign with no loss.
  run cutRestoreOldIdFaultTest = restoredState.expect(not(SignOnlyAfterLoss))
  // s1's list at 1 ends by age while the slice is behind, after s1's list was written again at 5 and 6; the log is
  // restored under a new identity, and r1 reads the identities again on its next connection. By the one look the list
  // written again, first written at 1, counts at r1's place, so r1 copies u3 for s1. Taken by plain listAt there,
  // r1 would know no list of s1 and pass u3 (the search's trace in profile cutCases, one session).
  run cutAgedListRestoreCaseTest =
    initProfile("cutCases").then(publish("B")).then(handle("r1", "s1", false)).then(readList("r2", false))
      .then(tick(MAXAGE)).then(reconnectAt("r2", 0)).then(pause("r1")).then(publish("B")).then(pause("r2")).then(resume("r2"))
      .then(resume("r1")).then(rewrite("s1")).then(tick(4)).then(rewrite("s1")).then(ageLog).then(tick(MAXAGE))
      .then(publish("B")).then(reconnectAt("r1", CLOCK)).then(readList("r1", false)).then(logRestore(7)).then(tick(LIFE))
      .then(tick(MAXAGE)).then(reconnectAt("r1", CLOCK)).then(publish("B")).then(logCut(7)).then(reconnectAt("r2", CLOCK))
      .then(readIds("r1")).then(readIds("r2")).then(tick(1)).then(tick(LIFE)).then(tick(MIN)).then(tick(MAXAGE))
      .then(tick(MIN)).then(tick(MAXAGE)).then(tick(STALL)).then(tick(LIFE)).then(tick(STALL)).then(reconnectAt("r1", CLOCK))
      .then(reconnectAt("r2", CLOCK)).then(readIds("r2")).then(tick(STALL)).then(tick(MIN)).then(readIds("r1"))
      .then(handle("r1", "s1", false)).then(writeRow("r1", "s1")).then(readList("r2", false)).then(writePlace("r1"))
      .then(readList("r1", true)).then(tick(1)).then(handle("r1", "s1", false))
      .expect(AtLeastOnce and nodes.get("r1").lst.get("s1") != NOLIST and nodes.get("r1").pend.get("s1").st == "out")

  // Messages that ended by age before the slice read them (draft v87 point 2), with profile "gapCases". These runs
  // start with "gap"; those ending in "Test" run in every mode, those ending in "Single" in the single modes
  // (`./run-wa.sh gapruns`). Each case run must pass on the form; each fault's run passes on its copy and fails on
  // the form.
  // r1 reads both sessions' lists (numbers 1 and 2) and writes its place (2).
  action gapStart: bool =
    initProfile("gapCases")
      .then(handle("r1", "s1", false)).then(handle("r1", "s1", false))
      .then(handle("r1", "s2", false)).then(handle("r1", "s2", false))
      .then(wk("r1"))
  action gapMsgs: bool = publish("B").then(publish("B"))
  // The slice cannot write while u3 and u4 come (numbers 3 and 4); 10 minutes later both sessions' lists are written
  // again (5 and 6); 72 hours on, the log removes 1 to 4 by their age (first number 5), and r1 opens a new connection.
  action gapDays: bool =
    tick(LIFE).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE - 1))
      .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(r1Again)
  action gapState: bool = gapStart.then(gapMsgs).then(gapDays)
  action pushFrom(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage == "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage == "client").oneOf() push(w),
  }
  // r handles s's place once, with a write that is stored and answered.
  action written(r: str, s: str): bool = handle(r, s, false).then(pushFrom(r)).then(storeFrom(r))
  // r passes s's lists (5 and 6) and copies u7 (number 7).
  action gapOn(r: str, s: str): bool = handle(r, s, false).then(handle(r, s, false)).then(written(r, s))
  action r2After: bool = pause("r1").then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
  // The gap entries for the log's lost numbers (`gapLog` > 0) and the missing-row gaps (`row_lost`, `gapLog` = 0),
  // counted apart. After a stop of more than 71 hours each row's list is that old too, so R2 (2) owes each session a
  // `row_lost` before a new owner's first write of its row, also a session served past the lost numbers (INFRA-8632
  // 93cfa204, e89cbac8): a decided, sometimes needless notice, beside the log's gap.
  def logGapsOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.gapTo > 0 and c.gapLog > 0)
  def rowLostOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.gapTo > 0 and c.gapLog == 0)
  val oneEntryEach: bool = SESSIONS.forall(s => logGapsOf(s).size() == 1)
  val rowLostOnce: bool = SESSIONS.forall(s => rowLostOf(s).size() <= 1)
  // r2, the new owner, writes each session's missing-row gap first.
  action r2RowsLost: bool = missingRowGap("r2", "s1").then(missingRowGap("r2", "s2"))

  // One owner: r1 writes each session one entry (s1's at number 1, s2's at 2), which names no message and holds 4 as
  // the last number that ended unread and 3 as the first that the session missed. Then it passes the lists, copies
  // u7 for both, and its place reaches 7.
  run gapEntriesCaseTest =
    gapState.then(written("r1", "s1")).then(written("r1", "s2")).then(publish("B"))
      .then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and oneEntryEach and bkt.pseq == 7
        and copyAt(1).logId == 0 and copyAt(1).gapTo == 4 and copyAt(1).gapFrom == 3)
  // A quiet log: r1 has copied u3 and u4 for both and written its place (4) before the 72 hours, so the first number
  // (5) is one above the place, and no entry is written.
  run gapQuietCaseTest =
    gapStart.then(gapMsgs)
      .then(written("r1", "s1")).then(written("r1", "s1")).then(written("r1", "s2")).then(written("r1", "s2"))
      .then(wk("r1")).then(gapDays).then(publish("B")).then(gapOn("r1", "s1")).then(gapOn("r1", "s2")).then(wk("r1"))
      .expect(allHold and mbox.copies.forall(c => c.gapTo == 0) and mbox.last == 6 and bkt.pseq == 7)
  // A takeover right after the gap: r1 has stored both entries and nothing of its state, and stops. r2's look takes
  // the tail read's copies, the two entries, which name no log number: no sign. r2 writes each session's missing-row
  // gap; its tail read raises each session's mark to 4, so r2 passes the gap for both without a second entry, then
  // copies u7.
  action gapTakenState: bool = gapState.then(written("r1", "s1")).then(written("r1", "s2")).then(r2After)
  run gapTakeoverCaseTest =
    gapTakenState.then(r2RowsLost).then(handle("r2", "s1", false)).then(handle("r2", "s2", false)).then(publish("B"))
      .then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and SignOnlyAfterLoss and not(bkt.sign) and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA1: each entry names number 4 as a copy names its message, with its store time. The look reads the log at
  // 4, finds no message there and a time under 71 hours, and raises a sign with no loss.
  run gapNamesMessageFaultTest = gapTakenState.expect(bkt.sign and not(SignOnlyAfterLoss))
  // Fault GA4: the entry leaves the session's mark where it was, so r2's tail read raises s1's number alone, and r2
  // writes s1 a second entry for the same numbers.
  run gapNotInRowFaultTest = gapTakenState.then(missingRowGap("r2", "s1")).then(written("r2", "s1")).expect(not(GapOnce))
  // A server that lost its files leads (row 6 of INFRA-8632 81d4fa47): r1's place is at 2, whose entry is a few
  // seconds old; the log's first number rises to 5 with no time, and u5 comes at number 5. At s1's turn r1 looks at
  // the entry at its place, below the first number and less than 71 hours old, and raises the sign.
  action lostStartState: bool = gapStart.then(gapMsgs).then(loseStart).then(publish("B")).then(handle("r1", "s1", false))
  run gapLostStartCaseTest = lostStartState.expect(allHold and SignOnlyAfterLoss and bkt.sign)
  // Fault GA5: the first number alone decides, and s1's gap entry is sent instead of the sign.
  run gapLostStartFaultTest = lostStartState.expect(not(GapNotForLoss))
  // A stop after one entry: r1 has stored s1's entry and stops. r2 writes each session's missing-row gap; its tail
  // read raises s1's mark to 4; r2 passes the gap for s1 and writes s2's entry.
  run gapStopCaseTest =
    gapState.then(written("r1", "s1")).then(r2After).then(r2RowsLost).then(handle("r2", "s1", false))
      .then(written("r2", "s2")).then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // The same stop after s1's row and m (single writes): m (1) covers s1's entry, so r2's tail read finds nothing, and
  // r2 passes the gap for s1 by its row, which names 4.
  run gapStopAfterRowCaseSingle =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After).then(r2RowsLost)
      .then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and oneEntryEach and rowLostOnce and bkt.pseq == 7)
  // Fault GA4 there: s1's row keeps the mark that it had (none), and r2 writes s1 a second entry.
  run gapNotInRowFaultSingle =
    gapState.then(written("r1", "s1")).then(writeRow("r1", "s1")).then(writeM("r1")).then(r2After)
      .then(missingRowGap("r2", "s1")).then(written("r2", "s1")).expect(not(GapOnce))
  // A session served past the gap: r1 has copied u3 and u4 for s1 and written its state (s1's row names 4), but has
  // not got to s2, so its place stays at 2. After the 72 hours r1 stops. r2 starts at 3 for both and writes each
  // session's missing-row gap: s1's row has reached 4, so s1 gets no entry for the log's gap; s2 gets one.
  action gapServedState: bool =
    gapStart.then(gapMsgs).then(written("r1", "s1")).then(written("r1", "s1")).then(wk("r1")).then(gapDays)
      .then(r2After)
  run gapServedCaseTest =
    gapServedState.then(r2RowsLost).then(handle("r2", "s1", false)).then(written("r2", "s2"))
      .then(publish("B")).then(gapOn("r2", "s1")).then(gapOn("r2", "s2")).then(wk("r2"))
      .expect(allHold and logGapsOf("s1") == Set() and logGapsOf("s2").size() == 1 and rowLostOnce and bkt.pseq == 7)
  // Fault GA3: r2 writes s1 an entry over its row, which has reached 4: a session served past the numbers is told.
  run gapServedAgainFaultTest =
    gapServedState.then(missingRowGap("r2", "s1")).then(written("r2", "s1")).expect(not(GapOnce))
  // Fault GA2: r1 sends both entries and moves each session's place past the gap at once; it writes its place (4)
  // and stops before the entries are stored. r2 starts at 5: no entry for the log's gap is ever written (s1's
  // missing-row gap names no log number), and u7's copy for s1 comes with nothing before it.
  run gapPlaceFirstFaultTest =
    gapState.then(handle("r1", "s1", false)).then(handle("r1", "s2", false)).then(wk("r1")).then(r2After)
      .then(publish("B")).then(missingRowGap("r2", "s1")).then(gapOn("r2", "s1"))
      .expect(not(GapEntryFirst) and not(AtLeastOnce))
  // An answer lost: r1's entry for s2 is stored, but its answer is lost. r1's place stays at 2 until r1 reads the
  // stream's headers, which find the entry and raise s2's mark to 4; only then does its place pass the gap.
  action gapLostState: bool =
    gapState.then(written("r1", "s1")).then(handle("r1", "s2", false)).then(pushFrom("r1")).then(storeLost)
      .then(wk("r1"))
  run gapLostWaitsCaseTest = gapLostState.expect(allHold and bkt.pseq == 2)
  run gapLostAnswerCaseTest =
    gapLostState.then(resolve("r1", "s2")).then(wk("r1")).expect(allHold and oneEntryEach and bkt.pseq == 4)

  // ---------------- C30: a row that falls back (INFRA-8632 77a77e60, cb9b3e87; one session, "single-own") ----------------
  pure val K1: Key = { num: 1, mlog: 1, mseq: 2, e: 1 }
  // The log's first entries and copies 1 and 2 end by age (list 1 goes, as list 5 stands).
  action endedUnread: bool = ageLog.then(ageLog).then(ageLog).then(expireCopy).then(expireCopy)
  // From `initRowLoss`: s1's row is gone, r2 takes over before r1 writes again, and copies 1 and 2 end unread before
  // r2's first write, whose comparison with the mailbox's newest number finds nothing standing.
  action goneTakeover: bool =
    initRowLoss("rowLossZero").then(rowBack("s1", ZERO)).then(takeover("r2")).then(endedUnread)
  // r2 writes the missing-row gap at 3 and then the copy of 4 at 4, which names the gap; s1's program, at 0, reads
  // the gap first.
  run goneRowCaseRow = goneTakeover.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault zero-row-no-gap: no gap; the copy of 4 names no copy before it, as none stands, and s1's program, at 0,
  // reads past copies 1 and 2 with no notice.
  run zeroRowNoGapFaultRow = goneTakeover.then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1"))
    .expect(not(LossTold))
  // Rule A: the row falls back to 1 while r1 runs, after s1's program has read copy 1. r1 copies 4 (copy 3), and its
  // row write is refused; it reads the older row and keeps its own number (3). The 72 hours pass, the log's entries and
  // copies 1 to 3 end, a message comes at 6, and r1's copy of it is refused (nothing stands): r1 reads its own copy 3,
  // which has ended, and writes again naming 3 as the copy before, so s1's program hears of the loss.
  action runningRefused: bool = initRowLoss("rowLoss").then(sessRead("s1")).then(rowBack("s1", K1))
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
  action laterCopy: bool = tick(MAXAGE).then(reconnect("r1")).then(readIds("r1"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(publish("B")).then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  run refusedRowKeptCaseRow = runningRefused.then(laterCopy).expect(LossTold and copyAt(4).prev == 3)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run adoptOlderRowFaultRow = runningRefused.then(laterCopy).expect(not(LossTold))
  // A running owner finds its row gone (design line 395, calls v99: "One owner writes none"): s1's row is deleted while
  // r1 runs; r1 copies 4 (copy 3, number 3) and its row write is refused by the delete. r1 keeps its number, writes no
  // missing-row gap, and writes its row again on the revision that it read.
  action runningGone: bool = initRowLoss("rowLoss").then(rowBack("s1", ZERO))
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(writeRow("r1", "s1"))
  run runningGoneCaseRow = runningGone.then(writeRow("r1", "s1"))
    .expect(LossTold and nodes.get("r1").owe == Set() and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").num == 3)
  // Fault running-owner-tells: the refusal owes the missing-row gap, and r1, the owner that ran all along, writes it.
  run runningOwnerTellsFaultRow = runningGone.then(missingRowGap("r1", "s1"))
    .expect(mbox.copies.exists(c => c.gapTo > 0 and c.gapLog == 0))
  // tinyRow's trace to depth 6: s1's row is deleted before r1 has written it, and r1 passes list 1, so its key holds
  // number 0 and list 1. Its row write is refused by the delete; the stored row is at r1's number but names no list
  // entry, so the row stays to be written, and r1 writes it again with list 1 before its place passes that list.
  action runningZero: bool = initProfile("tinyRow").then(rowBack("s1", ZERO)).then(handle("r1", "s1", false))
    .then(writeRow("r1", "s1"))
  run runningZeroCaseRow = runningZero.then(writeRow("r1", "s1"))
    .expect(NoRepeat and nodes.get("r1").owe == Set() and mbox.copies.forall(c => c.gapTo == 0)
      and bkt.keys.get("s1") == nodes.get("r1").key.get("s1") and bkt.keys.get("s1").e == 1)
  // Fault refusal-clears-by-number: the stored number (0) has reached r1's own, so r1 takes the row as written, and
  // the bucket keeps a row that names no list entry while r1's names list 1.
  run refusalClearsFaultRow = runningZero
    .expect(not(nodes.get("r1").dirty.contains("s1")) and bkt.keys.get("s1") != nodes.get("r1").key.get("s1"))
  // The branch with an earlier value: the row falls back to 1, naming list 1, after s1's program has read copy 1; r2
  // takes over before r1 writes again, and the log's first entries and copies 1 and 2 end before r2's first write.
  // List 1 no longer stands, so r2 writes the missing-row gap first (3), and its copy of 4 names it (4): s1's program
  // reads the gap (INFRA-7180 d4276f58: with ages in their order, the row's entry tells the older row).
  action olderRowGone: bool = initRowLoss("rowLoss").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(endedUnread)
  run olderRowCaseRow = olderRowGone.then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Fault older-row-no-age-check: no gap; r2's copy of 4 is refused, r2 reads its own copy 1, which has ended, and
  // writes again naming 1: s1's program, at 1, reads past copy 2 with no notice.
  run olderRowNoAgeCheckFaultRow = olderRowGone.then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
    .expect(not(LossTold))
  // The aged starts reach the same ends as the traces whose first steps they stand for.
  run agedOlderRowCaseRow = initRowLoss("rowAged").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  run agedGoneRowCaseRow = initRowLoss("rowAgedZero").then(takeover("r2")).then(missingRowGap("r2", "s1"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and ses.get("s1").place == 4 and copyAt(3).gapTo > 0 and copyAt(4).prev == 3)
  // Rule B at a renewal: from "rowRenew", s1's program reads copy 1 and the row falls back to 1 (list 1, an hour old);
  // r2 takes over and passes list 5, written again after copy 2, so its first write is the row's renewal: it compares
  // first and writes the row at 3 with list 5. The 72 hours pass, the log's first entries and copies 1 to 3 end, and a
  // message comes at 6: r2's copy of it is refused, r2 reads its own copy 3, which has ended, and writes again naming
  // 3, so s1's program hears of the loss.
  action renewedRow: bool = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
  action renewedLater: bool = tick(MAXAGE).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  run renewedRowCaseRow = renewedRow.then(renewedLater)
    .expect(LossTold and bkt.keys.get("s1").e == 5 and copyAt(4).prev == 3)
  // Fault renew-without-compare: the renewal writes the row at 1 with list 5, and from then on the row looks right;
  // r2's copy of 6 names 1, and s1's program, at 1, reads past copies 2 and 3 with no notice.
  run renewWithoutCompareFaultRow = renewedRow.then(renewedLater).expect(not(LossTold))
  // A list written again after the takeover (6), and r2's first write only after the copies have ended: list 1 no
  // longer stands, so r2 writes the missing-row gap first, and s1's program reads it.
  run lateReadRowCaseRow = initRowLoss("rowRenew").then(sessRead("s1")).then(rowBack("s1", K1)).then(takeover("r2"))
    .then(rewrite("s1")).then(tick(MAXAGE)).then(reconnect("r2")).then(readIds("r2"))
    .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(expireCopy).then(expireCopy)
    .then(missingRowGap("r2", "s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(4).gapTo > 0 and ses.get("s1").place == 4)
  // tinyRow's trace at depth 10: r1 passes list 1 and sends its copy of A (at 2) on 0; r2 takes over before that copy
  // lands, so its tail read finds nothing, and passes list 1; then r1's copy lands at 1.
  action copyLandsAfterTakeover: bool = initProfile("tinyRow").then(publish("A")).then(handle("r1", "s1", false))
    .then(handle("r1", "s1", false)).then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
  // r2's first write is for A: rule B raises its number to 1 with A's mark, so r2 passes A, and its row names 1.
  run judgedAfterBCaseRow = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and bkt.keys.get("s1").num == 1 and nodes.get("r2").cmp == Set())
  // Fault copied-judged-before-b: r2 judges A by its key before B, and copies it again on 1, the raised number.
  run copiedJudgedBeforeBFaultRow = copyLandsAfterTakeover.then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(not(NoRepeat))
  // R2 (1), "rowBegan": the place passed list 4, which lies at or after `began` (2), so the missing row was lost. r2
  // writes the missing-row gap (2) first, and its copy of 5 names it (3): s1's program reads the gap.
  run beganCaseRow = initBegan("rowBegan").then(takeover("r2")).then(missingRowGap("r2", "s1")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  // Fault began-by-rests-on: list 4 rests on 1, which lies below `began`, so r2 takes the row as never written; its
  // copy of 5 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run beganByRestsOnFaultRow = initBegan("rowBegan").then(takeover("r2")).then(publish("A"))
    .then(handle("r2", "s1", false)).then(pushAny).then(storeAny).then(sessRead("s1"))
    .expect(not(LossTold))
  // "rowBeganLost": r2 starts at 3, which `began` names; the newest list at or below it, 1, lies below, so the missing
  // row was not lost: rule B raises s1's number to the mailbox's newest (2), and r2's copy of 4 names it.
  run beganLostCaseRow = initBegan("rowBeganLost").then(takeover("r2")).then(handle("r2", "s1", false)).then(pushAny)
    .then(storeAny).then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (1, 3) and mbox.copies.forall(c => c.gapTo == 0) and copyAt(3).prev == 2)
  // "rowRestored": s1's list carries first_write, so it is not new; no list of s1 lies at or below the place, and
  // `began` names the log's earlier identity: the missing row was lost. r2 writes the gap (2) before the row and the
  // copy of 2 (3), and s1's program reads the gap.
  run restoredCaseRow = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(missingRowGap("r2", "s1")).then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false))
    .then(pushAny).then(storeAny).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and copyAt(2).gapTo > 0 and copyAt(3).prev == 2)
  // Fault written-back-as-new: r2 takes the list written back as new and writes the row at 0 with no gap; its copy of
  // 2 names none, and s1's program, at 0, reads past copy 1 with no notice.
  run writtenBackAsNewFaultRow = initBegan("rowRestored").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).expect(not(LossTold))
  // "rowRestoredNew": the log and the bucket both came back new; r2 starts below s1's list written back at 1, and
  // `began` names the log's present identity. The list is not new (first_write, and copies stand), but nothing was
  // passed under this bucket: no gap, and s1's first row takes the mailbox's newest number (2).
  run restoredNewCaseRow = initBegan("rowRestoredNew").then(takeover("r2")).then(handle("r2", "s1", false))
    .then(writeRow("r2", "s1")).then(publish("A")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .then(sessRead("s1")).then(sessRead("s1")).then(sessRead("s1"))
    .expect(LossTold and bkt.began == (2, 0) and mbox.copies.forall(c => c.gapTo == 0) and bkt.keys.get("s1").num == 2
      and copyAt(3).prev == 2)
  // "rowFirstLost": r1 copies A and B (copies 1 and 2), and the bucket comes back empty before any row or place. r2
  // starts below list 1, and its tail read raises s1's number to 2 with B's mark. Copies stand, so s1 is not new: r2
  // passes A and B, and its copy of C (the third message, of topic B) names 2.
  action firstLostTakeover: bool = initProfile("rowFirstLost").then(publish("A")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(handle("r1", "s1", false)).then(pushAny).then(storeAny).then(bucketLoss).then(takeover("r2"))
    .then(handle("r2", "s1", false))
  run firstListCaseRow = firstLostTakeover.then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
    .expect(ChainIntact and NoRepeat and mbox.copies.size() == 3 and copyAt(3).prev == 2)
  // Where a first row on 0 does harm: r2 writes s1's first row (2) while copies 1 and 2 stand; then the 72 hours pass,
  // and both copies end unread. r2 passes A and B by its mark, and its copy of C on 2 is refused (nothing stands);
  // r2's own copy 2 has ended, so it writes again on 0 naming 2, and s1's program hears of the loss.
  action firstLostEnded: bool = firstLostTakeover.then(writeRow("r2", "s1")).then(tick(MAXAGE)).then(reconnect("r2"))
    .then(readIds("r2")).then(expireCopy).then(expireCopy).then(handle("r2", "s1", false)).then(handle("r2", "s1", false))
    .then(publish("B")).then(handle("r2", "s1", false)).then(pushAny).then(storeAny)
  run firstListEndedCaseRow = firstLostEnded.then(check("r2", "s1")).then(resend("r2", "s1")).then(pushAny)
    .then(storeAny).then(sessRead("s1")).expect(LossTold and copyAt(3).prev == 2)
  // Fault first-list-starts-at-zero: at list 1, r2 starts s1's row at 0 and reads no mailbox, and writes the row on 0.
  // Its copy of C goes on 0 at once and names 0: s1's program, at 0, reads past copies 1 and 2 with no notice.
  run firstListAtZeroFaultRow = firstLostEnded.then(sessRead("s1")).expect(not(LossTold))
  // Rule A from the aged start with one message to come ("rowAgedPub"): r1's row write is refused, and r1 keeps its
  // own number (3); its copy of 6 is refused (nothing stands), r1 reads its own copy 3, which has ended, and writes
  // again naming 3, so s1's program hears of the loss.
  action agedPubCopy: bool = initRowLoss("rowAgedPub").then(writeRow("r1", "s1")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(handle("r1", "s1", false)).then(pushAny).then(storeAny)
    .then(check("r1", "s1")).then(resend("r1", "s1")).then(pushAny).then(storeAny).then(sessRead("s1"))
  run agedPubRefusedCaseRow = agedPubCopy.expect(LossTold and copyAt(4).prev == 3)
  // Fault adopt-older-row: r1 takes the older row (1), and its copy of 6 names 1: s1's program, at 1, reads past
  // copies 2 and 3 with no notice.
  run agedPubAdoptFaultRow = agedPubCopy.expect(not(LossTold))
  // The missing-row gap and the copy below it (design line 630): the former owner's copy of A is in flight when r2
  // takes over, and lands after r2's tail read. "Gone": r1 has written s1's row (list 1) and its place past list 1,
  // and the row is deleted before the takeover, so the row was lost (R2 (1)). "Aged": s1's row names list 1, 71 hours
  // old or more (R2 (2)). In both, r2 writes the gap first and raises its mark to the message of the newest copy, so
  // it passes A.
  action goneWhileSent: bool = initProfile("tinyRow").then(publish("A")).then(handle("r1", "s1", false))
    .then(writeRow("r1", "s1")).then(writePlace("r1")).then(rowBack("s1", ZERO)).then(handle("r1", "s1", false))
    .then(pushAny).then(takeover("r2")).then(storeAny).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
  run rowLostGoneCaseRow = goneWhileSent
    .expect(NoRepeat and mbox.copies.size() == 2 and copyAt(2).gapTo > 0 and copyAt(2).prev == 1
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 3)
  action agedWhileSent: bool = initRowLoss("rowLoss").then(handle("r1", "s1", false)).then(pushAny).then(takeover("r2"))
    .then(storeAny).then(missingRowGap("r2", "s1")).then(handle("r2", "s1", false))
  run rowLostAgedCaseRow = agedWhileSent
    .expect(NoRepeat and mbox.copies.size() == 4 and copyAt(4).gapTo > 0 and copyAt(4).prev == 3
      and nodes.get("r2").pend.get("s1").st == "idle" and nodes.get("r2").sc.get("s1") == 5)
  // Fault row-lost-keeps-mark: the gap leaves r2's mark below A, and r2 copies A again.
  run rowLostKeepsMarkGoneFaultRow = goneWhileSent.then(pushAny).then(storeAny).expect(not(NoRepeat))
  run rowLostKeepsMarkAgedFaultRow = agedWhileSent.then(pushAny).then(storeAny).expect(not(NoRepeat))
  // tinyLost's trace to depth 10: r1 passes list 1 and sends its copy of A; r2 takes over, the bucket comes back
  // empty (no owner, no row, no `began`), r2 passes list 1, and r1's copy lands at 1. r2's rule decides by what it
  // read at its takeover: no list of s1 was passed (place 0) since `began` (1, 0), so no gap is owed, and rule B
  // raises r2's number and mark over A. Its row write is then refused, and with no owner in the bucket r2 stops.
  action lostAfterTakeover: bool = initProfile("tinyLost").then(publish("A")).then(handle("r1", "s1", false))
    .then(handle("r1", "s1", false)).then(takeover("r2")).then(bucketLoss).then(pushAny)
    .then(handle("r2", "s1", false)).then(storeAny)
  run takeoverReadCaseRow = lostAfterTakeover.then(handle("r2", "s1", false)).then(writeRow("r2", "s1"))
    .expect(NoRepeat and mbox.copies.size() == 1 and nodes.get("r2").owe == Set() and nodes.get("r2").cmp == Set()
      and nodes.get("r2").role == "standby" and bkt.keys.get("s1") == ZERO)
  // A step of scripts alone, in no step set and no profile: one takeover more than the profile allows, for the order
  // below, which needs two (tinyRow's search has one).
  action addTakeover: bool = all {
    env' = { ...env, budget: env.budget.set("takeover", env.budget.get("takeover") + 1) },
    log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  // Design line 115 at the next owner's tail read: from `goneWhileSent`, r1's copy of A stands at 1 and r2's
  // missing-row gap at 2, and r2 stops before its row. r1 comes back on a new connection and takes over again; its
  // tail read finds the gap as the newest entry, which names no log number, and takes the mark from the copy below
  // it. r1 owes the row's gap too (the row is still gone), writes it (3), and passes A. The refusal (`check`) takes
  // the mark by the same rule, with no scripted case here; the design's fault gap-loses-copy-floor tests it live.
  action gapHidesState: bool = goneWhileSent.then(tick(LIFE)).then(reconnect("r1")).then(readIds("r1"))
    .then(readList("r1", false)).then(addTakeover).then(takeover("r1")).then(missingRowGap("r1", "s1"))
    .then(handle("r1", "s1", false))
  run gapHidesCopyCaseRow = gapHidesState
    .expect(NoRepeat and mbox.copies.size() == 3 and nodes.get("r1").pend.get("s1").st == "idle"
      and nodes.get("r1").sc.get("s1") == 3 and nodes.get("r1").key.get("s1").mseq == 2)
  // Fault gap-hides-copy: the tail read and the gap take the mark from the newest entry alone, and r1 copies A again.
  run gapHidesCopyFaultRow = gapHidesState.then(pushAny).then(storeAny).expect(not(NoRepeat))
}

// Scripted runs of module wayAPaths.
module wayAPathsRuns {
  import wayAPaths.*

  // R4: c moves here owed from place 2, then its program writes a list without T. With the read-back judging by the
  // newest list, u3 is passed over for c, though c's move list owed it.
  run newestListBehindTest =
    pinit("behind")
      .then(ppublish("T")).then(pmove(2)).then(plist("c", Set()))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(not(AtLeastOnceP))

  // S2: a chain of three: b replaces a, c moves here and replaces b. With only the direct predecessor's name added,
  // c's list lacks a's name: a's next direct message goes to a and b, and c, which holds a's mail now, never gets it.
  run directPredecessorOnlyTest =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(not(AtLeastOnceP))

  // C1: Chain's rules, then FastChain's order: b replaces a, its names come and it reads a's old mailbox; c moves here
  // and replaces b, its names come, then b signs in again. With the names that came through b kept, c's list keeps a's
  // name, so c gets a's direct mail while b is live (the form before INFRA-7180's chain sign-in repair).
  run chainSigninTest =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c")).then(psignin("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .expect(not(DirectMailPrivate) and chainMoveSeen)

  // The same chain with the repair: a's mail published before b signs in again goes to c, and the one after it to b
  // alone, since a's name came to c through b.
  run chainSigninCaseTest =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c")).then(ppublish("Da")).then(psignin("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1"))
      .then(pbatch("r1"))
      .expect(DirectMailPrivate and AtLeastOnceP and chainMoveSeen and boxes.get("b").indices().exists(i => boxes.get("b")[i] == 10)
        and not(boxes.get("c").indices().exists(i => boxes.get("c")[i] == 10)))

  // B2: b replaces a, its names come and it reads a's old mailbox; b's list ends; a message to a is published, and only
  // then does c move here, replace b and name b and a. The ended list keeps a's name, so the copy goes into b's
  // mailbox, and c reads it there. Fault S5 drops the inherited names at the end: b, which is to get it, never does.
  action endedList =
    pinit("chain")
      .then(preplace("b")).then(pnames("b"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(preadOld("b", "a"))
      .then(plistEnd("b")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
      .then(pmove(0)).then(preplace("c")).then(pnames("c"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
  run endedListTest = endedList.expect(not(AtLeastOnceP))
  run endedListCaseTest = endedList.then(preadOld("c", "b"))
    .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("b").indices().exists(i => boxes.get("b")[i] == 6)
      and oldRead.contains(("c", 6)))

  // Item 5: a's program writes a list that names b's direct name and not T. The list is refused whole, so a's list
  // before it (T) still counts: a gets the message of T and not b's direct mail.
  action foreignNameList =
    pinit("behind")
      .then(plist("a", Set("Db"))).then(ppublish("T")).then(ppublish("Db"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pbatch("r1"))
  run foreignNameListCaseTest = foreignNameList
    .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("a") == [4])
  // Fault P1, the rule before BRIEF5: the list counts with the foreign name filtered out, so a follows nothing.
  run listFilteredTest = foreignNameList.expect(not(AtLeastOnceP) and DirectMailPrivate)
  // Fault S1: the list counts whole, so a gets b's direct mail instead of T.
  run uncheckedDirectNameTest = foreignNameList.expect(not(AtLeastOnceP) and not(DirectMailPrivate))

  // Item 11: direct mail for c waits in the log (Dc at 3, then T at 4) when c starts here as a new session at 5. Its
  // first list starts a mark from 3; the read-back copies Dc and not T, and the mark goes.
  action newWithMail =
    pinit("newSession")
      .then(ppublish("Dc")).then(ppublish("T")).then(pnew("c"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pbatch("r1"))
  run newWithMailCaseTest =
    newWithMail.then(prbStep("r1")).then(prbStep("r1")).then(prbStep("r1")).then(pclear("r1", "c")).then(pbatch("r1"))
      .expect(AtLeastOnceP and DirectMailPrivate and boxes.get("c") == [3] and not(pb.marks.get("c").on))
  // Fault D1: the first list starts no mark, and Dc, which waited for c, is never copied.
  run newNoMarkTest = newWithMail.expect(not(AtLeastOnceP))

  // T3: a is replaced by b and b's names come; a wakes (signs in again), so Da leaves b's list and a gets its direct
  // mail; a leaves again (its list ends), and its ended list keeps Da, since no later list holds it.
  action wakeLeave: bool =
    pinit("chain").then(preplace("b")).then(pnames("b")).then(psignin("a")).then(ppublish("Da"))
      .then(plistEnd("a")).then(ppublish("Da"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1"))
      .then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pliveStep("r1")).then(pbatch("r1"))
  run wakeLeaveCaseTest =
    wakeLeave.expect(AtLeastOnceP and DirectMailPrivate and boxes.get("a") == [6, 8] and boxes.get("b") == [])
  // Fault "ended-drops-own" (T3): an ended list drops its own direct name, and Da after a left lands nowhere.
  run endedDropsOwnTest = wakeLeave.expect(not(AtLeastOnceP))
}

// Point 3's "A session can be behind" and point 6's "A successor follows the direct name" of version 24, with
// INFRA-8633's conditions (a5fc45a4) and INFRA-8632's refinements (c6fa7b91). Copies are appended by point 3's rule
// alone (a copy of a message at or below the session's last copy is there already), which module wayA checks.
module wayAPaths {
  import waFault.*

  pure val PSESS = Set("a", "b", "c")
  // The chain: b replaces a, then c replaces b. c moves to this path.
  pure val PRED = Map("a" -> "", "b" -> "a", "c" -> "b")
  pure val SUCC = Map("a" -> "b", "b" -> "c", "c" -> "")
  pure val DNAME = Map("a" -> "Da", "b" -> "Db", "c" -> "Dc")
  pure val DOWNER = Map("Da" -> "a", "Db" -> "b", "Dc" -> "c")
  pure val PTOPICS = Set("T", "Da", "Db", "Dc")
  pure val PREPS = Set("r1", "r2")
  pure val PKEYS = Set("publish", "move", "list", "replace", "names", "signin", "crash", "takeover", "readOld", "end", "new")
  pure val PPROFILES = Set("behind", "chain", "fastChain", "newSession")

  // A log entry: a message; a program's list ("list"); a move to this path with the place it is owed from ("move");
  // a sign-in that replaces the session's predecessor ("replace"); predecessors' names that the read service adds
  // after its link check ("names"); a replaced session that signs in again ("signin"); the end of a session's list
  // ("end").
  type PEnt = { kind: str, topic: str, sess: str, topics: Set[str], start: int, names: Set[str] }
  type PMark = { on: bool, from: int }
  // envoy_fanout: the slice's place and each session's behind mark.
  type PBucket = { pos: int, marks: str -> PMark }
  // A replica: owner or standby; the live path's place; the read-back reader's place; the marks in memory.
  type PRep = { role: str, live: int, rb: int, marks: str -> PMark }
  type PEnv = { profile: str, budget: str -> int }

  var penv: PEnv
  var plog: int -> PEnt
  var plast: int
  // Each session's mailbox: the log places of its copies in stored order.
  var boxes: str -> List[int]
  var pb: PBucket
  var preps: str -> PRep
  // What each successor read once from its predecessor's mailbox, and whether it has read.
  var oldRead: Set[(str, int)]
  var readDone: Set[(str, str)]

  pure val NOENT: PEnt = { kind: "none", topic: "", sess: "", topics: Set(), start: -1, names: Set() }
  pure val OFF: PMark = { on: false, from: 0 }
  pure def lastOf(l: List[int]): int = l.foldl(0, (a, x) => if (x > a) x else a)

  pure def pbudgets(p: str): str -> int =
    val m =
      if (p == "behind") Map("publish" -> 4, "move" -> 1, "list" -> 1, "crash" -> 1, "takeover" -> 1)
      else if (p == "chain" or p == "fastChain")
        Map("publish" -> 4, "move" -> 1, "list" -> 1, "replace" -> 2, "names" -> 2, "signin" -> 1, "readOld" -> 3, "end" -> 1)
      // c starts here as a new session while direct mail for it waits in the log (item 11).
      else if (p == "newSession") Map("publish" -> 3, "new" -> 1, "list" -> 1, "crash" -> 1, "takeover" -> 1)
      else Map()
    PKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  def pallowed(k: str): bool = penv.budget.get(k) > 0
  def pspend(k: str): PEnv = { ...penv, budget: penv.budget.set(k, penv.budget.get(k) - 1) }
  def pe(q: int): PEnt = plog.get(q)
  def placesBefore(q: int): Set[int] = 1.to(q - 1).filter(p => p <= plast)
  def recOf(s: str, kind: str, q: int): Set[int] = placesBefore(q).filter(p => pe(p).kind == kind and pe(p).sess == s)
  // A list in which the program writes another session's direct name is refused whole (the draft, point 10; a5fc45a4,
  // rule 2 point 1): it counts for nobody, and the session's list before it stays.
  def refusedList(p: int): bool = pe(p).kind == "list" and pe(p).topics.exists(t => t != "T" and t != DNAME.get(pe(p).sess))
  // The records of s that count at q: its list and move records before q; for the read-back, also the move record
  // whose start lies before q, since the mark holds the list that counted at the session's place. Fault S1 takes a
  // refused list; fault P1 takes it with the foreign names filtered out (the rule before BRIEF5).
  def recsAt(s: str, q: int, back: bool): Set[int] =
    1.to(plast).filter(p => pe(p).sess == s and
      (FAULT == "unchecked-direct-name" or FAULT == "list-filtered" or not(refusedList(p))) and (
      ((pe(p).kind == "list" or pe(p).kind == "move" or pe(p).kind == "end" or pe(p).kind == "new") and p < q) or
      (back and (pe(p).kind == "move" or (pe(p).kind == "new" and pe(p).start >= 0)) and pe(p).start < q)))
  def onPath(s: str, q: int): bool = recsAt(s, q, false) != Set()

  // The program's topics of s that count at q.
  def progTopics(s: str, q: int, back: bool): Set[str] =
    val newest = recsAt(s, q, back).fold(0, (a, p) => if (p > a) p else a)
    // Before a new session's first list the read-back copies its direct mail alone.
    val ts = if (newest == 0 or (pe(newest).kind == "new" and newest >= q)) Set() else pe(newest).topics
    if (FAULT == "list-filtered") ts.filter(t => t == "T" or t == DNAME.get(s)) else ts
  // The names that the read service added for s before q, less each replaced session that signed in again since, and
  // less each name that came to s through such a session (c6fa7b91; the draft, point 10). Fault S3 keeps the names of
  // a session that signed in again; fault C1 keeps the names that came through it.
  def addedNames(s: str, q: int): Set[str] =
    val ns = recOf(s, "names", q).fold(Set(), (acc, p) => acc.union(pe(p).names))
    ns.filter(x => FAULT == "woken-name-kept" or (recOf(x, "signin", q) == Set() and
      (FAULT == "through-names-kept" or throughSessions(x, s).forall(y => recOf(y, "signin", q) == Set()))))
      .map(x => DNAME.get(x))
  // The sessions of the chain between replaced session x and its successor s, through which x's name came to s.
  pure def throughSessions(x: str, s: str): Set[str] =
    if (SUCC.get(x) == s or SUCC.get(x) == "") Set() else Set(SUCC.get(x))
  // An ended list keeps every direct name, its own and those it inherited, until a later list (another session's
  // names) takes the name (draft v11, dispatch://INFRA-7053/comment/761ec6f9-43c5-4b98-a3b1-3c53ed69a006, row 1).
  // Fault S5 drops the inherited names at the end.
  def endedAt(s: str, q: int): bool =
    val rs = 1.to(plast).filter(p => p < q and pe(p).sess == s and
      (pe(p).kind == "list" or pe(p).kind == "move" or pe(p).kind == "end" or pe(p).kind == "new"))
    rs != Set() and pe(rs.fold(0, (a, p) => if (p > a) p else a)).kind == "end"
  // A later list takes x's name from s only while that list's session still holds it: a name that the read service
  // added and that went back when x signed in again was not taken.
  def takenFrom(s: str, x: str, q: int): bool =
    1.to(plast).exists(p => p < q and pe(p).kind == "names" and pe(p).sess != s and pe(p).names.contains(x)
      and addedNames(pe(p).sess, q).contains(DNAME.get(x)))
  // What fan-out copies to s at place q, on the live path or on the read-back.
  def follows(s: str, q: int, back: bool): Set[str] =
    if (recsAt(s, q, back) == Set()) Set()
    else if (endedAt(s, q))
      (if (takenFrom(s, s, q) or FAULT == "ended-drops-own") Set() else Set(DNAME.get(s)))
        .union(if (FAULT == "ended-drops-inherited") Set() else addedNames(s, q).filter(d => not(takenFrom(s, DOWNER.get(d), q))))
    else progTopics(s, q, back).union(Set(DNAME.get(s))).union(addedNames(s, q))

  // ---- Who is to get a message (ghost) ----
  // The session's own topics at q: the newest list record before q, or the move record whose start lies before q.
  // A moved session's arrears before its move record fall due once the slice's place passes that record.
  def trueRecs(s: str, q: int): Set[int] = 1.to(plast).filter(p => pe(p).sess == s and not(refusedList(p)) and
    ((pe(p).kind == "list" and p < q) or (pe(p).kind == "end" and p < q) or (pe(p).kind == "new" and p < q) or
      (pe(p).kind == "move" and pe(p).start < q and (p < q or p <= pb.pos))))
  // A new session gets the direct mail that waits for it (the draft, R1), due once the slice's place passes its first
  // list.
  def newWaits(s: str, q: int): bool = 1.to(plast).exists(p => pe(p).kind == "new" and pe(p).sess == s and q < p and p <= pb.pos)
  def trueTopics(s: str, q: int): Set[str] =
    val newest = trueRecs(s, q).fold(0, (a, p) => if (p > a) p else a)
    if (newest == 0) Set() else pe(newest).topics.filter(t => t == "T")
  // Direct mail of x at q belongs to the newest session of x's chain whose replacing sign-in came before q, unless the
  // replaced one signed in again.
  def replacedBefore(x: str, q: int): bool =
    SUCC.get(x) != "" and recOf(SUCC.get(x), "replace", q) != Set() and recOf(x, "signin", q) == Set()
  def chainOwner(x: str, q: int): str =
    if (not(replacedBefore(x, q))) x
    else
      val y = SUCC.get(x)
      if (not(replacedBefore(y, q))) y else SUCC.get(y)
  def chainPath(x: str, q: int): Set[str] =
    if (not(replacedBefore(x, q))) Set(x)
    else if (not(replacedBefore(SUCC.get(x), q))) Set(x, SUCC.get(x))
    else Set(x, SUCC.get(x), SUCC.get(SUCC.get(x)))
  def toGetP(s: str, q: int): bool =
    val e = pe(q)
    if (e.topic == "T") trueTopics(s, q).contains("T")
    else chainOwner(DOWNER.get(e.topic), q) == s and (trueRecs(s, q) != Set() or newWaits(s, q))
  // Held: a copy in the session's mailbox, or one it read from its predecessor's mailbox; until it has read that
  // mailbox, a copy there below the place where its name was added waits for that one read. A successor inherits every
  // replaced session of its chain (INFRA-8632, d8ca2598) and reads each one's old mailbox up to that one's place.
  def namesFor(y: str, x: str): int =
    recOf(y, "names", plast + 1).filter(p => pe(p).names.contains(x)).fold(0, (a, p) => if (a == 0 or p < a) p else a)
  def inherited(s: str): Set[str] = Set(PRED.get(s), if (PRED.get(s) == "") "" else PRED.get(PRED.get(s))).exclude(Set(""))
  // A copy of inherited direct mail in an inherited session's mailbox counts until the successor has read it, while the
  // read service has added no names for the successor yet, or added that session's name above the copy.
  def heldP(s: str, q: int): bool =
    boxes.get(s).indices().exists(i => boxes.get(s)[i] == q) or oldRead.contains((s, q)) or
      (pe(q).topic != "T" and recOf(s, "replace", plast + 1) != Set() and
        inherited(s).exists(x => not(readDone.contains((s, x))) and
          (recOf(s, "names", plast + 1) == Set() or (namesFor(s, x) > 0 and q < namesFor(s, x))) and
          boxes.get(x).indices().exists(i => boxes.get(x)[i] == q)))

  // a and b follow T; c starts on another path.
  action pinit(p: str): bool = all {
    penv' = { profile: p, budget: pbudgets(p) },
    plog' = Map(1 -> { ...NOENT, kind: "list", sess: "a", topics: Set("T") }, 2 -> { ...NOENT, kind: "list", sess: "b", topics: Set("T") }),
    plast' = 2,
    boxes' = PSESS.mapBy(s => []),
    pb' = { pos: 0, marks: PSESS.mapBy(s => OFF) },
    preps' = Map("r1" -> { role: "owner", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) },
                 "r2" -> { role: "standby", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) }),
    oldRead' = Set(), readDone' = Set(),
  }

  action pappend(k: str, e: PEnt): bool = all {
    pallowed(k),
    plog' = plog.put(plast + 1, e), plast' = plast + 1, penv' = pspend(k),
    boxes' = boxes, pb' = pb, preps' = preps, oldRead' = oldRead, readDone' = readDone,
  }
  action ppublish(t: str): bool = pappend("publish", { ...NOENT, kind: "msg", topic: t })
  // A program writes its list; it may name another session's direct name.
  action plist(s: str, ts: Set[str]): bool = all { onPath(s, plast + 1), pappend("list", { ...NOENT, kind: "list", sess: s, topics: ts }) }
  // c moves to this path; its old path confirmed up to `start`.
  action pmove(start: int): bool = all {
    not(onPath("c", plast + 1)), start < plast,
    pappend("move", { ...NOENT, kind: "move", sess: "c", topics: Set("T"), start: start }),
  }
  // y signs in as the successor of its predecessor, which is no longer live. In the "chain" profile c replaces b only
  // after b's names were added and b read a's old mailbox; "fastChain" drops that order.
  action preplace(y: str): bool = all {
    PRED.get(y) != "", recOf(y, "replace", plast + 1) == Set(), onPath(y, plast + 1),
    PRED.get(y) == "a" or recOf(PRED.get(y), "replace", plast + 1) != Set(),
    penv.profile != "chain" or PRED.get(y) == "a" or (namesFor(PRED.get(y), "a") > 0 and readDone.contains((PRED.get(y), "a"))),
    pappend("replace", { ...NOENT, kind: "replace", sess: y, names: Set(PRED.get(y)) }),
  }
  // The read service checks the whole chain and adds to the newest session the names of every replaced predecessor
  // (a5fc45a4, rule 2 point 2); fault S2 adds only the direct one.
  action pnames(y: str): bool =
    val preds = Set(PRED.get(y)).union(
      if (FAULT != "direct-predecessor-only" and PRED.get(PRED.get(y)) != "" and recOf(PRED.get(y), "replace", plast + 1) != Set())
        Set(PRED.get(PRED.get(y))) else Set())
    all {
      recOf(y, "replace", plast + 1) != Set(), not(replacedBefore(y, plast + 1)),
      recOf(y, "names", plast + 1).forall(p => pe(p).names != preds),
      pappend("names", { ...NOENT, kind: "names", sess: y, names: preds }),
    }
  // A replaced session signs in again.
  action psignin(x: str): bool = all {
    SUCC.get(x) != "", recOf(SUCC.get(x), "replace", plast + 1) != Set(),
    pappend("signin", { ...NOENT, kind: "signin", sess: x }),
  }
  // A session's list ends (its own end, or its age).
  action plistEnd(s: str): bool = all { onPath(s, plast + 1), not(endedAt(s, plast + 1)), pappend("end", { ...NOENT, kind: "end", sess: s }) }
  // A new session's first list (the draft, point 2): it is behind only if NATS says that messages lie under one of its
  // direct names, and then from the first of them.
  action pnew(s: str): bool =
    val waiting = 1.to(plast).filter(p => pe(p).kind == "msg" and pe(p).topic == DNAME.get(s))
    val start = if (waiting == Set()) -1 else waiting.fold(plast, (a, p) => if (p < a) p else a) - 1
    all { not(onPath(s, plast + 1)), pappend("new", { ...NOENT, kind: "new", sess: s, topics: Set("T"), start: start }) }

  // The successor reads each inherited session's old mailbox once, with its own number: every copy below the place P
  // where that session's name was added, once fan-out's slice has passed P (c6fa7b91, d8ca2598). Fault S4 reads first,
  // up to the slice's place, before the name is added.
  action preadOld(y: str, x: str): bool =
    val p0 = namesFor(y, x)
    val upTo = if (FAULT == "read-before-name") pb.pos + 1 else p0
    all {
      pallowed("readOld"), inherited(y).contains(x), not(readDone.contains((y, x))), recOf(y, "replace", plast + 1) != Set(),
      if (FAULT == "read-before-name") true else p0 > 0 and pb.pos >= p0,
      oldRead' = oldRead.union(boxes.get(x).foldl(Set(), (acc, q) =>
        if (q < upTo and pe(q).topic != "T") acc.union(Set((y, q))) else acc)),
      readDone' = readDone.union(Set((y, x))),
      penv' = pspend("readOld"),
      plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, preps' = preps,
    }

  def addTo(bs: str -> List[int], s: str, q: int): str -> List[int] =
    if (lastOf(bs.get(s)) >= q) bs else bs.set(s, bs.get(s).append(q))

  // The live path handles the entry at its place for every session that is not behind; a behind session is skipped
  // (a5fc45a4, rule 1 point 2). Fault R1 copies to it too. A move record starts the session's mark, and so does a new
  // session's first list when direct mail waits for it; fault D1 starts none for a new session.
  action pliveStep(r: str): bool =
    val me = preps.get(r)
    val q = me.live
    val e = pe(q)
    val gets = PSESS.filter(s => e.kind == "msg" and follows(s, q, false).contains(e.topic) and
      (FAULT == "live-copies-behind" or not(me.marks.get(s).on)))
    val anyOn = PSESS.exists(s => me.marks.get(s).on)
    val startsMark = e.kind == "move" or (e.kind == "new" and e.start >= 0 and FAULT != "new-no-mark")
    all {
      me.role == "owner", q <= plast,
      boxes' = gets.fold(boxes, (bs, s) => addTo(bs, s, q)),
      preps' = preps.set(r, {
        ...me, live: q + 1,
        marks: if (startsMark) me.marks.set(e.sess, { on: true, from: e.start + 1 }) else me.marks,
        rb: if (not(startsMark)) me.rb else if (not(anyOn) or e.start + 1 < me.rb) e.start + 1 else me.rb,
      }),
      penv' = penv, plog' = plog, plast' = plast, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  // One read-back reader for the slice, from the lowest mark, for every behind session, by the topics that counted at
  // each place, applying list changes in the log's order. Fault R4 uses the session's newest topics.
  action prbStep(r: str): bool =
    val me = preps.get(r)
    val q = me.rb
    val e = pe(q)
    val gets = PSESS.filter(s => me.marks.get(s).on and me.marks.get(s).from <= q and e.kind == "msg" and
      follows(s, if (FAULT == "newest-list-behind") me.live else q, true).contains(e.topic))
    all {
      me.role == "owner", PSESS.exists(s => me.marks.get(s).on), q < me.live,
      boxes' = gets.fold(boxes, (bs, s) => addTo(bs, s, q)),
      preps' = preps.set(r, { ...me, rb: q + 1 }),
      penv' = penv, plog' = plog, plast' = plast, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  // The mark goes only once the read-back has reached the live path's place (a5fc45a4, rule 1 point 3). Fault R3 lets
  // it go earlier.
  action pclear(r: str, s: str): bool =
    val me = preps.get(r)
    all {
      me.role == "owner", me.marks.get(s).on,
      me.rb >= me.live or (FAULT == "mark-cleared-early" and me.rb > me.marks.get(s).from),
      preps' = preps.set(r, { ...me, marks: me.marks.set(s, OFF) }),
      penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  // The place and the marks go into one batch conditional on the owner key (a5fc45a4, rule 1 point 1). Fault R2 writes
  // the place first and the marks in a later write.
  action pbatch(r: str): bool =
    val me = preps.get(r)
    all {
      me.role == "owner",
      pb' = { pos: me.live - 1, marks: if (FAULT == "place-before-mark") pb.marks else me.marks },
      penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, preps' = preps, oldRead' = oldRead, readDone' = readDone,
    }
  action pmarks(r: str): bool = all {
    preps.get(r).role == "owner", FAULT == "place-before-mark",
    pb' = { ...pb, marks: preps.get(r).marks },
    penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, preps' = preps, oldRead' = oldRead, readDone' = readDone,
  }

  action pcrash(r: str): bool = all {
    pallowed("crash"), preps.get(r).role == "owner",
    preps' = preps.set(r, { role: "standby", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) }),
    penv' = pspend("crash"), plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
  }
  // A new owner goes on from the bucket's place, with its marks; its read-back starts at the lowest mark.
  action ptakeover(r: str): bool =
    val low = PSESS.fold(pb.pos + 1, (a, s) => if (pb.marks.get(s).on and pb.marks.get(s).from < a) pb.marks.get(s).from else a)
    all {
      pallowed("takeover"), preps.get(r).role != "owner", not(PREPS.exists(x => preps.get(x).role == "owner")),
      preps' = preps.set(r, { role: "owner", live: pb.pos + 1, rb: low, marks: pb.marks }),
      penv' = pspend("takeover"), plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  action pstep: bool = any {
    nondet t = PTOPICS.oneOf() ppublish(t),
    nondet s = PSESS.oneOf() nondet ts = PTOPICS.powerset().oneOf() plist(s, ts),
    nondet st = 0.to(plast).oneOf() pmove(st),
    nondet y = PSESS.oneOf() any {
      preplace(y), pnames(y), psignin(y), plistEnd(y), pnew(y), nondet x = PSESS.oneOf() preadOld(y, x),
    },
    nondet r = PREPS.oneOf() any {
      pliveStep(r), prbStep(r), pbatch(r), pmarks(r), pcrash(r), ptakeover(r),
      nondet s = PSESS.oneOf() pclear(r, s),
    },
  }

  // P1 for behind sessions and successors: each message at or below the slice's place that a session is to get is in
  // its mailbox, or was read from its predecessor's, or the session's mark in the bucket still owes it.
  val AtLeastOnceP: bool = 1.to(pb.pos).forall(q =>
    q > plast or pe(q).kind != "msg" or PSESS.forall(s =>
      toGetP(s, q) implies (heldP(s, q) or (pb.marks.get(s).on and pb.marks.get(s).from <= q))))

  // A session's direct mail is copied only into its own mailbox and those of its proven successors: the sessions of
  // its chain whose replacing sign-in came before the message, while it has not signed in again.
  val DirectMailPrivate: bool = PSESS.forall(y => boxes.get(y).indices().forall(i =>
    val q = boxes.get(y)[i]
    pe(q).topic == "T" or chainPath(DOWNER.get(pe(q).topic), q).contains(y)))

  // Observations.
  val behindCaughtUpSeen: bool = PSESS.exists(s => pe(1.to(plast).fold(1, (a, p) => if (pe(p).kind == "move") p else a)).kind == "move")
    and boxes.get("c").length() >= 2 and not(pb.marks.get("c").on) and pb.pos >= plast
  val chainMoveSeen: bool = recOf("c", "names", plast + 1).exists(p => pe(p).names.size() == 2) and
    boxes.get("c").indices().exists(i => pe(boxes.get("c")[i]).topic == "Da")
  val newBehindSeen: bool = 1.to(plast).exists(p => pe(p).kind == "new" and pe(p).start >= 0) and pb.marks.get("c").on
  val signinSeen: bool = 1.to(plast).exists(p => pe(p).kind == "signin") and pb.pos >= plast
  val oldReadSeen: bool = oldRead != Set()
}

module wayAPathsSim {
  import wayAPaths.*
  action init = nondet p = PPROFILES.oneOf() pinit(p)
  action initBehind = pinit("behind")
  action initChain = pinit("chain")
  action initFastChain = pinit("fastChain")
  action initNewSession = pinit("newSession")
  action step = pstep
}

// A marked (suspended) session in way A: fan-out's answer to a mark (INFRA-9512's marks-way-a-md v1, rules 2, 4, 5
// and 10) and the wake for a mark without a list (dispatch://INFRA-9512/comment/23cce316-8dcf-4f9c-8167-2f93c37661b0).
// The answer is its own key, `mail.<owner>.<session>`, written on the condition of the revision that its writer read
// (the page, "The keys"), apart from the batch of the slice's place. One marked session m follows topic T.
module wayAMarks {
  import waFault.*

  pure val MREPS = Set("r1", "r2")
  pure val MKEYS = Set("publish", "mark", "handle", "pause", "crash", "takeover", "stop", "logRestore")
  pure val MPROFILES = Set("answer", "longStop")

  // A log entry: a message on T, or m's list.
  type MEnt = { kind: str, uid: int }
  type MLog = { id: int, first: int, last: int, ents: int -> MEnt }
  // A copy in m's mailbox: the log place of its message, with the log's identity, and its number.
  type MCopy = { logId: int, seq: int, uid: int, num: int }
  type MAnswer = { id: int, kind: str, upTo: int }
  // envoy_fanout: the owner key, and the slice's place and newest number, written in one batch on the owner key.
  type MBucket = { rev: int, owner: str, logId: int, pos: int, newest: int }
  // `answer`: the answer in memory; `ansRev`: the revision of the answer key that the replica last read or wrote;
  // `ansDirty`: the answer in memory is not written yet.
  type MRep = {
    role: str, paused: bool, rev: int, logId: int, live: int, newest: int, seenId: int, target: int, answer: MAnswer,
    ansRev: int, ansDirty: bool,
  }
  type MEnv = { profile: str, budget: str -> int, uid: int }

  var menv: MEnv
  var mlg: MLog
  var mcopies: List[MCopy]
  // The read service's place for m: the copy up to which all is handled.
  var mplace: int
  // The owner's mark: its id, whether it stands, and (ghost) the newest message published before it.
  var mark: { id: int, stands: bool, upTo: int }
  var mb: MBucket
  // The answer key `mail.<owner>.<session>` and its revision.
  var mail: { rev: int, answer: MAnswer }
  var mreps: str -> MRep
  // Ghost: each message that m is to get; m follows T throughout, whatever the log still holds of its list.
  var owed: Set[int]

  pure val NOANS: MAnswer = { id: 0, kind: "none", upTo: 0 }
  def mallowed(k: str): bool = menv.budget.get(k) > 0
  def mspend(k: str): MEnv = { ...menv, budget: menv.budget.set(k, menv.budget.get(k) - 1) }
  def newestNum: int = mcopies.foldl(0, (a, c) => if (c.num > a) c.num else a)
  // m's list that counts at q, as the log still holds it.
  def hasList(q: int): bool = mlg.first.to(q - 1).exists(p => p <= mlg.last and mlg.ents.get(p).kind == "list")
  def listInLog: bool = mlg.first.to(mlg.last).exists(p => mlg.ents.get(p).kind == "list")
  def copyOf(u: int): int = mcopies.foldl(0, (a, c) => if (c.uid == u) c.num else a)
  pure def mbudgets(p: str): str -> int =
    val m =
      if (p == "answer") Map("publish" -> 3, "mark" -> 2, "handle" -> 2, "pause" -> 1, "crash" -> 1, "takeover" -> 1)
      else if (p == "longStop") Map("publish" -> 2, "mark" -> 1, "handle" -> 1, "stop" -> 2, "takeover" -> 1, "logRestore" -> 1)
      else Map()
    MKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  action minit(p: str): bool =
    val rep0 = {
      role: "standby", paused: false, rev: 1, logId: 1, live: 2, newest: 0, seenId: 0, target: 0, answer: NOANS,
      ansRev: 0, ansDirty: false,
    }
    all {
      menv' = { profile: p, budget: mbudgets(p), uid: 1 },
      mlg' = { id: 1, first: 1, last: 1, ents: Map(1 -> { kind: "list", uid: 1 }) },
      mcopies' = [], mplace' = 0, mark' = { id: 0, stands: false, upTo: 0 },
      mb' = { rev: 1, owner: "r1", logId: 1, pos: 1, newest: 0 },
      mail' = { rev: 0, answer: NOANS },
      mreps' = Map("r1" -> { ...rep0, role: "owner" }, "r2" -> rep0),
      owed' = Set(),
    }

  action mkeep: bool = all {
    mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, mreps' = mreps, owed' = owed,
  }

  action mpublish: bool =
    val u = menv.uid + 1
    all {
      mallowed("publish"),
      mlg' = { ...mlg, last: mlg.last + 1, ents: mlg.ents.put(mlg.last + 1, { kind: "msg", uid: u }) },
      owed' = owed.union(Set(u)),
      menv' = { ...mspend("publish"), uid: u },
      mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, mreps' = mreps,
    }
  // The owner suspends the agent: a mark with a new id.
  action msuspend: bool = all {
    mallowed("mark"),
    mark' = { id: mark.id + 1, stands: true, upTo: menv.uid },
    menv' = mspend("mark"),
    mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mb' = mb, mail' = mail, mreps' = mreps, owed' = owed,
  }
  // The agent handles its mail while no mark stands, or once fan-out said that mail waits; that ends the mark.
  action mhandle: bool = all {
    mallowed("handle"), newestNum > mplace,
    not(mark.stands) or (mail.answer.id == mark.id and mail.answer.kind == "waits"),
    mplace' = newestNum, mark' = { ...mark, stands: false },
    menv' = mspend("handle"),
    mlg' = mlg, mcopies' = mcopies, mb' = mb, mail' = mail, mreps' = mreps, owed' = owed,
  }
  // Fan-out stands still past the log's age: the age limit takes m's list, which a suspended session cannot send again.
  action mexpire: bool = all {
    mallowed("stop"), mlg.first <= mlg.last, MREPS.forall(r => mreps.get(r).paused or mreps.get(r).role != "owner"),
    mlg' = { ...mlg, first: mlg.first + 1 },
    menv' = mspend("stop"), mkeep,
  }
  // A restore of the log keeps up to k under a new identity; it can bring back a log from before m's last list.
  action mlogRestore(k: int): bool = all {
    mallowed("logRestore"), mlg.first - 1 <= k, k < mlg.last,
    mlg' = { id: mlg.id + 1, first: mlg.first, last: k, ents: mlg.ents.keys().filter(q => q <= k).mapBy(q => mlg.ents.get(q)) },
    menv' = mspend("logRestore"), mkeep,
  }

  action msetRep(r: str, me: MRep): bool = all {
    mreps' = mreps.set(r, me),
    menv' = menv, mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, owed' = owed,
  }
  action mpause(r: str): bool = all {
    mallowed("pause"), not(mreps.get(r).paused),
    mreps' = mreps.set(r, { ...mreps.get(r), paused: true }),
    menv' = mspend("pause"), mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail,
    owed' = owed,
  }
  action mresume(r: str): bool = all { mreps.get(r).paused, msetRep(r, { ...mreps.get(r), paused: false }) }
  action mcrash(r: str): bool = all {
    mallowed("crash"), mreps.get(r).role == "owner",
    mreps' = mreps.set(r, { ...mreps.get(r), role: "standby", paused: false }),
    menv' = mspend("crash"), mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail,
    owed' = owed,
  }

  // Rule 2's answer: mail waits when the newest copy is above the place.
  def answerFor(newest: int): MAnswer =
    if (newest > mplace) { id: mark.id, kind: "waits", upTo: newest } else { id: mark.id, kind: "nothing", upTo: newest }

  // The comparison of rule 5: an answer "nothing waits up to N" below the newest number becomes "waits", and a standing
  // mark without a list gets one wake (rule 10). Fault K3 leaves the comparison out of a slice start; fault M1 never
  // stores the wake.
  def compared(a: MAnswer, n: int, atStart: bool): MAnswer =
    val stale = a.kind == "nothing" and a.id == mark.id and n > a.upTo
    val noList = mark.stands and not(listInLog)
    if (stale and not(atStart and FAULT == "start-without-compare")) { id: mark.id, kind: "waits", upTo: n }
    else if (noList and FAULT != "no-wake-without-list") { id: mark.id, kind: "waits", upTo: n }
    else a
  pure def withAnswer(me: MRep, a: MAnswer): MRep = { ...me, answer: a, ansDirty: me.ansDirty or a != me.answer }

  // A slice start, at a takeover or after a restore: the new owner reads the bucket and the answer key, raises the
  // newest number from the mailbox's tail, and compares.
  def started(me: MRep, rev: int): MRep =
    val n = newestNum
    val a = compared(mail.answer, n, true)
    {
      ...me, role: "owner", paused: false, rev: rev, logId: mlg.id,
      live: (if (mb.logId == mlg.id) mb.pos else mlg.first - 1) + 1,
      newest: n, seenId: mark.id, target: mlg.last, answer: a, ansRev: mail.rev, ansDirty: a != mail.answer,
    }

  // Rule 5's comparison once a minute, by the running owner.
  action mcompare(r: str): bool =
    val me = mreps.get(r)
    all {
      me.role == "owner", not(me.paused), me.logId == mlg.id, compared(me.answer, me.newest, false) != me.answer,
      msetRep(r, withAnswer(me, compared(me.answer, me.newest, false))),
    }

  action mtakeover(r: str): bool = all {
    mallowed("takeover"), mreps.get(r).role != "owner", not(mreps.get(r).paused),
    mb' = { ...mb, rev: mb.rev + 1, owner: r },
    mreps' = mreps.set(r, started(mreps.get(r), mb.rev + 1)),
    menv' = mspend("takeover"), mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mail' = mail, owed' = owed,
  }
  action mrestart(r: str): bool = all {
    mreps.get(r).role == "owner", not(mreps.get(r).paused), mreps.get(r).logId != mlg.id,
    msetRep(r, started(mreps.get(r), mreps.get(r).rev)),
  }

  // The live path copies each message that m follows by its list in the log. Every rise of a marked session's newest
  // number, also because the copy is found stored already, makes the answer "waits" (rule 4).
  action mlive(r: str): bool =
    val me = mreps.get(r)
    val q = me.live
    val e = mlg.ents.get(q)
    val found = if (e.kind == "msg") copyOf(e.uid) else 0
    val copy = e.kind == "msg" and hasList(q) and found == 0
    val n = if (copy) newestNum + 1 else if (found > me.newest) found else me.newest
    val a = if (n > me.newest and mark.stands and n > mplace) { id: mark.id, kind: "waits", upTo: n } else me.answer
    all {
      me.role == "owner", not(me.paused), me.logId == mlg.id, q <= mlg.last,
      mcopies' = if (copy) mcopies.append({ logId: mlg.id, seq: q, uid: e.uid, num: n }) else mcopies,
      mreps' = mreps.set(r, withAnswer({ ...me, live: q + 1, newest: n }, a)),
      menv' = menv, mlg' = mlg, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, owed' = owed,
    }

  // Rule 2: on a new id, fan-out reads the log's last message and answers once the slice and the session have passed
  // it. Fault K1 answers at once.
  action mseeMark(r: str): bool =
    val me = mreps.get(r)
    all { me.role == "owner", not(me.paused), mark.stands, me.seenId != mark.id, msetRep(r, { ...me, seenId: mark.id, target: mlg.last }) }
  action manswer(r: str): bool =
    val me = mreps.get(r)
    all {
      me.role == "owner", not(me.paused), mark.stands, me.seenId == mark.id, me.answer.id != mark.id,
      FAULT == "answer-before-passing" or me.live > me.target,
      msetRep(r, withAnswer(me, compared(answerFor(me.newest), me.newest, false))),
    }

  // The answer key is written on the condition of the revision that its writer read. A refused writer reads the key:
  // an answer to a newer id stands; one to the same id is compared again (rule 4). Fault K2 writes without the
  // condition.
  action mwrite(r: str): bool =
    val me = mreps.get(r)
    val ok = FAULT == "answer-without-condition" or mail.rev == me.ansRev
    val again =
      if (mail.answer.id > me.answer.id) mail.answer
      else if (mail.answer.id == me.answer.id) compared(mail.answer, me.newest, false)
      else me.answer
    all {
      me.role == "owner", not(me.paused), me.ansDirty,
      if (ok) all {
        mail' = { rev: mail.rev + 1, answer: me.answer },
        mreps' = mreps.set(r, { ...me, ansRev: mail.rev + 1, ansDirty: false }),
      } else all {
        mail' = mail,
        mreps' = mreps.set(r, { ...me, answer: again, ansRev: mail.rev, ansDirty: again != mail.answer }),
      },
      menv' = menv, mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, owed' = owed,
    }

  // The place and the newest number go into one batch conditional on the owner key, after the answer that the owner
  // holds is written (19769f08 writes both in one batch; with the place first, a crash between the two would leave
  // "nothing waits" past a copy until the next start's comparison).
  action mbatch(r: str): bool =
    val me = mreps.get(r)
    all {
      me.role == "owner", not(me.paused), not(me.ansDirty), mb.rev == me.rev,
      mb' = { ...mb, logId: me.logId, pos: me.live - 1, newest: me.newest },
      menv' = menv, mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mail' = mail, mreps' = mreps,
      owed' = owed,
    }

  action mstep: bool = any {
    mpublish, msuspend, mhandle, mexpire,
    nondet k = (mlg.first - 1).to(mlg.last).oneOf() mlogRestore(k),
    nondet r = MREPS.oneOf() any {
      mpause(r), mresume(r), mcrash(r), mtakeover(r), mrestart(r), mlive(r), mseeMark(r), manswer(r), mwrite(r),
      mbatch(r), mcompare(r),
    },
  }

  // If a marked session has a copy above its place, its answer is not "nothing waits" once the slice has passed that
  // copy's message.
  val MarkedNotFrozenWithMail: bool =
    not(mark.stands) or mail.answer.id != mark.id or mail.answer.kind != "nothing" or
      not(mcopies.indices().exists(i => mcopies[i].num > mplace and mcopies[i].logId == mb.logId and mcopies[i].seq <= mb.pos))
  // A marked session that holds no copy of a message it is to get is woken once the slice has passed that message.
  // Checked once fan-out has written an answer to the standing mark's id.
  val MarkedWokenForMail: bool =
    not(mark.stands) or mail.answer.id != mark.id or mail.answer.kind == "waits" or
      not(mlg.first.to(mb.pos).exists(q => mb.logId == mlg.id and q <= mlg.last and mlg.ents.get(q).kind == "msg" and
        copyOf(mlg.ents.get(q).uid) == 0 and owed.contains(mlg.ents.get(q).uid)))
  // R8, "What waited before the agent suspends is handled before the suspend completes": "nothing waits" answers the
  // standing mark only when each message that m is to get, published before the mark and still in the log, has a copy
  // that m has handled.
  val NothingMeansHandled: bool =
    not(mark.stands) or mail.answer.id != mark.id or mail.answer.kind != "nothing" or
      mlg.first.to(mlg.last).forall(q =>
        val u = mlg.ents.get(q).uid
        mlg.ents.get(q).kind != "msg" or u > mark.upTo or not(owed.contains(u)) or (copyOf(u) > 0 and copyOf(u) <= mplace))

  val answerSeen: bool = mark.stands and mail.answer.id == mark.id and mail.answer.kind == "waits" and mark.id >= 1
  val nothingSeen: bool = mark.stands and mail.answer.id == mark.id and mail.answer.kind == "nothing"
  val listLostSeen: bool = mark.stands and not(listInLog) and mlg.last > mlg.first
}

module wayAMarksSim {
  import wayAMarks.*
  action init = nondet p = MPROFILES.oneOf() minit(p)
  action initAnswer = minit("answer")
  action initLongStop = minit("longStop")
  action step = mstep
}

// Scripted runs of module wayAMarks.
module wayAMarksRuns {
  import wayAMarks.*

  val mAllHold: bool = MarkedNotFrozenWithMail and MarkedWokenForMail and NothingMeansHandled
  // u2 is published and copied, m handles it, and the owner suspends m; r1 sees the mark.
  action handledThenMark =
    minit("answer").then(mpublish).then(mlive("r1")).then(mhandle).then(msuspend).then(mseeMark("r1"))

  // A stored "nothing waits": r1 has passed the log's last message, and m has handled its copy.
  run answerNothingCaseTest =
    handledThenMark.then(manswer("r1")).then(mwrite("r1")).then(mbatch("r1")).expect(nothingSeen and mAllHold)

  // K1: u2 is published, the owner suspends m, and r1 answers at once, before it has passed u2: "nothing waits" while
  // u2 has no copy yet.
  run answerBeforePassingTest =
    minit("answer").then(mpublish).then(msuspend).then(mseeMark("r1")).then(manswer("r1")).then(mwrite("r1"))
      .expect(not(NothingMeansHandled))

  // K2: r1 answers "nothing waits up to 1" and pauses before it writes. r2 takes over, copies u3, writes "waits" and
  // its place past u3; r1 then writes its old answer over the new one.
  run answerWithoutConditionTest =
    handledThenMark.then(manswer("r1")).then(mpause("r1"))
      .then(mpublish).then(mtakeover("r2")).then(mlive("r2")).then(mlive("r2")).then(mwrite("r2")).then(mbatch("r2"))
      .then(mresume("r1")).then(mwrite("r1"))
      .expect(not(MarkedNotFrozenWithMail))

  // K3: r1 has stored "nothing waits up to 1" and its place; it copies u3, and crashes before its answer and its batch.
  // r2 starts without the comparison, passes u3 again without a rise (the copy is there), and writes its place past it.
  run startWithoutCompareTest =
    handledThenMark.then(manswer("r1")).then(mwrite("r1")).then(mbatch("r1"))
      .then(mpublish).then(mlive("r1")).then(mcrash("r1"))
      .then(mtakeover("r2")).then(mlive("r2")).then(mbatch("r2"))
      .expect(not(MarkedNotFrozenWithMail))
}

// Profile "premise fails", kept for the record and not extended. INFRA-6722 decided that every hub server runs with
// `sync_interval: always` (dispatch://INFRA-7053/comment/8ee799db-b3fe-49ef-bbba-aade13849d17), so the model takes the
// premise that a confirmed write is lost only together with a new identity of the store; this module models the losses
// that keep the identity, which the premise rules out. The losses with a new identity are in module wayA.
// Losses that no server reports (01287e32, step 4, "A loss that no server reports", and step 2 and the log's sign as
// edited on 28 December): the mailbox stream or the log loses its last confirmed writes under the same identity, and
// envoy_fanout can lose its own last writes. One slice with one owner, which can crash and start again from
// envoy_fanout. Module wayA's time margin, privacy, read service and second owner are left out; one step of time is
// 5 s, as there. The live path reads the log one entry at a time and copies it for each session that is not behind;
// a session that is behind is copied by the read-back from its mark.
module wayALoss {
  import waFault.*

  pure val LSESS = Set("s1", "s2")
  pure val LMIN = 12
  pure val TEN = 120
  pure val LKEYS = Set("publish", "mloss", "lloss", "bloss", "crash")
  pure val LPROFILES = Set("mboxLoss", "lossTwice", "caughtUp", "logLoss", "lateTakeover")

  // A log entry: its message and its stored time `t`; `uid` stands for the stored time to the nanosecond, which the
  // log's sign compares.
  type LEnt = { uid: int, t: int }
  // `epoch`: the log's leader and its leader_since (ClusterInfo.LeaderSince). A loss of confirmed writes needs an
  // election, so each loss in the model moves it; the model has no loss without one.
  type LLog = { first: int, last: int, ents: int -> LEnt, epoch: int }
  // A copy: its number, session, message (log number, and the log's loss value beside it), the copy before it, and
  // when NATS confirmed it.
  type LCopy = { at: int, sess: str, uid: int, lseq: int, lval: int, prev: int, st: int }
  type LMbox = { last: int, copies: Set[LCopy] }
  // `newest.<session>`: the newest copy's number, its message, and when NATS confirmed it.
  type LKey = { num: int, mseq: int, mval: int, t: int }
  type LMark = { on: bool, from: int }
  // envoy_fanout: the owner key's revision, the loss values of the mailbox stream and of the log, the slice's place
  // with the stored time of the message there, M, and each session's key and behind mark.
  type LBucket = {
    rev: int, mloss: int, lloss: int, pos: int, puid: int, pt: int, m: int, keys: str -> LKey, marks: str -> LMark,
  }
  // The log entry that the live path read, and the sessions it still has to copy it for.
  type LCur = { seq: int, uid: int, t: int, todo: Set[str] }
  // The owner: the live place, its keys and marks, the loss values it knows, the stored time of the last entry the
  // live path finished, the sign it saw ("", "mbox" or "log") and the session that showed it, since when a copy at
  // the owner's number was "not there yet", and whether the round's starting place was checked (fault G2).
  type LOwner = {
    rev: int, live: int, keys: str -> LKey, marks: str -> LMark, mloss: int, lloss: int, puid: int, pt: int,
    cur: LCur, sign: str, signSess: str, since: int, checked: bool, epoch0: int, rread: int -> int,
  }
  type LEnv = { profile: str, budget: str -> int, now: int, uid: int, vals: int }
  // Ghost: who is to get each message, the messages that a stored place passed, the copies that a mailbox loss took
  // and the stream's last number after it, the highest number written under each (session, mailbox loss value), and
  // whether a number was ever written lower under the same value.
  type LGhost = {
    due: int -> Set[str], passed: Set[int], lost: Set[(str, int)], lossAt: int, high: (str, int) -> int,
    lowered: bool,
  }

  var le: LEnv
  var llog: LLog
  var lmb: LMbox
  var lb: LBucket
  var lo: LOwner
  // envoy_fanout as it stood before the last declared mailbox loss, which a loss of its own last writes brings back.
  var lsnap: LBucket
  var lg: LGhost

  pure val LZERO: LKey = { num: 0, mseq: 0, mval: 0, t: 0 }
  pure val LOFF: LMark = { on: false, from: 0 }
  pure val NOCUR: LCur = { seq: 0, uid: 0, t: 0, todo: Set() }
  pure val LNONE: LCopy = { at: 0, sess: "", uid: 0, lseq: 0, lval: 0, prev: 0, st: 0 }
  pure def lmax(xs: Set[int]): int = xs.fold(0, (a, b) => if (b > a) b else a)
  pure def lmin2(a: int, b: int): int = if (a < b) a else b
  pure def keyOf(c: LCopy): LKey = { num: c.at, mseq: c.lseq, mval: c.lval, t: c.st }
  pure def highOf(g: LGhost, s: str, v: int): int = if (g.high.keys().contains((s, v))) g.high.get((s, v)) else 0
  // The ghost record of keys written under the mailbox loss value v.
  pure def written(g: LGhost, ks: str -> LKey, v: int): LGhost = {
    ...g,
    lowered: g.lowered or LSESS.exists(s => ks.get(s).num < highOf(g, s, v)),
    high: LSESS.fold(g.high, (h, s) => h.put((s, v), if (ks.get(s).num > highOf(g, s, v)) ks.get(s).num else highOf(g, s, v))),
  }
  pure def lbudgets(p: str): str -> int =
    val m =
      if (p == "mboxLoss") Map("publish" -> 3, "mloss" -> 1)
      else if (p == "lossTwice") Map("publish" -> 3, "mloss" -> 2, "bloss" -> 1)
      else if (p == "caughtUp") Map("publish" -> 2, "mloss" -> 1)
      else if (p == "logLoss") Map("publish" -> 5, "lloss" -> 1)
      else if (p == "lateTakeover") Map("publish" -> 4, "lloss" -> 1, "crash" -> 1)
      else Map()
    LKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  def lallowed(k: str): bool = le.budget.get(k) > 0
  def lspend(k: str): LEnv = { ...le, budget: le.budget.set(k, le.budget.get(k) - 1) }
  def lcopiesOf(s: str): Set[LCopy] = lmb.copies.filter(c => c.sess == s)
  def lcopyAt(a: int): LCopy = lmb.copies.filter(c => c.at == a).fold(LNONE, (x, c) => c)
  def llast(s: str): int = lmax(lcopiesOf(s).map(c => c.at))
  def inLog(u: int): bool = llog.first.to(llog.last).exists(q => llog.ents.get(q).uid == u)
  def seqOf(u: int): int = llog.first.to(llog.last).fold(0, (a, q) => if (llog.ents.get(q).uid == u) q else a)
  def uidAt(q: int): int = if (q >= llog.first and q <= llog.last) llog.ents.get(q).uid else 0
  def tAt(q: int): int = if (q >= llog.first and q <= llog.last) llog.ents.get(q).t else 0
  def lastBefore(t: int): int = llog.first.to(llog.last).filter(q => llog.ents.get(q).t < t).fold(llog.first - 1, (a, q) => if (q > a) q else a)
  // Step 2's newest-message rule: a message counts as copied for a session when its newest copy names it or a later
  // one under the same log loss value. Fault T8B compares log numbers without the loss value.
  def copiedL(k: LKey, q: int): bool = (FAULT == "no-log-loss-value" or k.mval == lo.lloss) and q <= k.mseq
  def lpassedUpTo(p: int): Set[int] = llog.first.to(p).filter(q => q <= llog.last).map(q => llog.ents.get(q).uid)

  // An append of message u (log number q) for session s on the condition of its number (01287e32, steps 3 and 4).
  // Below the owner's number the owner reads its own copy at the leader: another session's copy, or a copy of another
  // message, there means lost confirmed writes for certain; nothing above the stream's last copy is "not there yet",
  // and after a minute lost confirmed writes. Fault T8A is today's damage rule (it appends on the refusal's number,
  // naming its own number before); fault T8M is the minute rule alone (another session's copy at the number counts as
  // damage).
  type LApp = { stores: bool, sign: bool, wait: bool, copy: LCopy }
  def appendL(s: str, q: int, u: int): LApp =
    val k = lo.keys.get(s)
    val nl = llast(s)
    val own = lcopyAt(k.num)
    val foreign = k.num > 0 and own != LNONE and (own.sess != s or own.lseq != k.mseq or own.lval != k.mval)
    val notThere = k.num > lmb.last
    val damage = nl < k.num and (FAULT == "damage-rule" or (FAULT == "minute-only" and foreign))
    val stores = nl == k.num or damage
    {
      stores: stores,
      sign: not(stores) and (foreign or (notThere and lo.since >= 0 and le.now >= lo.since + LMIN)),
      wait: not(stores) and notThere and not(foreign),
      copy: { at: lmb.last + 1, sess: s, uid: u, lseq: q, lval: lo.lloss, prev: k.num, st: le.now },
    }

  action linit(p: str): bool =
    val caught = p == "caughtUp"
    val k2 = { num: 2, mseq: 2, mval: 0, t: 0 }
    val keys0 = if (caught) Map("s1" -> LZERO, "s2" -> k2) else LSESS.mapBy(s => LZERO)
    val marks0 = if (caught) Map("s1" -> { on: true, from: 1 }, "s2" -> LOFF) else LSESS.mapBy(s => LOFF)
    val b0 = {
      rev: 1, mloss: 0, lloss: 0, pos: if (caught) 2 else 0, puid: if (caught) 2 else 0, pt: 0,
      m: if (caught) 2 else 0, keys: keys0, marks: marks0,
    }
    all {
      // caughtUp: u1 and u2 were stored three hours ago; s2 holds them; s1 moved here and is behind from u1.
      le' = { profile: p, budget: lbudgets(p), now: if (caught) 180 * LMIN else 0, uid: if (caught) 2 else 0, vals: 0 },
      llog' = {
        first: 1, last: if (caught) 2 else 0, ents: if (caught) Map(1 -> { uid: 1, t: 0 }, 2 -> { uid: 2, t: 0 }) else Map(),
        epoch: 0,
      },
      lmb' =
        if (caught) { last: 2, copies: Set({ at: 1, sess: "s2", uid: 1, lseq: 1, lval: 0, prev: 0, st: 0 },
                                           { at: 2, sess: "s2", uid: 2, lseq: 2, lval: 0, prev: 1, st: 0 }) }
        else { last: 0, copies: Set() },
      lb' = b0, lsnap' = b0,
      lo' = {
        rev: 1, live: b0.pos + 1, keys: keys0, marks: marks0, mloss: 0, lloss: 0, puid: b0.puid, pt: 0, cur: NOCUR,
        sign: "", signSess: "", since: -1, checked: false, epoch0: 0, rread: Map(),
      },
      lg' = {
        due: if (caught) Map(1 -> LSESS, 2 -> LSESS) else Map(), passed: if (caught) Set(1, 2) else Set(), lost: Set(),
        lossAt: 0, high: Map(), lowered: false,
      },
    }

  action lpublish: bool =
    val u = le.uid + 1
    val q = llog.last + 1
    all {
      lallowed("publish"),
      llog' = { ...llog, last: q, ents: llog.ents.put(q, { uid: u, t: le.now }) },
      lg' = { ...lg, due: lg.due.put(u, LSESS) },
      le' = { ...lspend("publish"), uid: u },
      lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap,
    }
  action ltick(d: int): bool = all {
    le' = { ...le, now: le.now + d },
    llog' = llog, lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap, lg' = lg,
  }
  // The mailbox stream loses its copies above k under the same identity.
  action lmboxLoss(k: int): bool = all {
    lallowed("mloss"), k >= 0, k < lmb.last,
    lmb' = { last: k, copies: lmb.copies.filter(c => c.at <= k) },
    lg' = { ...lg, lost: lg.lost.union(lmb.copies.filter(c => c.at > k).map(c => (c.sess, c.uid))), lossAt: k },
    le' = lspend("mloss"), llog' = llog, lb' = lb, lo' = lo, lsnap' = lsnap,
  }
  // The log loses its entries above k under the same identity; new messages take their numbers.
  action llogLoss(k: int): bool = all {
    lallowed("lloss"), k >= llog.first - 1, k < llog.last,
    llog' = { ...llog, last: k, ents: llog.ents.keys().filter(q => q <= k).mapBy(q => llog.ents.get(q)), epoch: llog.epoch + 1 },
    le' = lspend("lloss"), lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap, lg' = lg,
  }

  // A new owner starts from envoy_fanout: the place, the marks, and the keys raised by the tail read from M + 1. It
  // reads the log's message at the highest log number that a copy above M names (step 2 as edited): another message
  // there, or none, is the log's sign. Fault T8E leaves that check out.
  def restartedFrom(b: LBucket): LOwner =
    val above = lmb.copies.filter(c => c.at > b.m)
    val ks = LSESS.mapBy(s =>
      val cs = above.filter(c => c.sess == s)
      if (cs == Set()) b.keys.get(s) else keyOf(lcopyAt(lmax(cs.map(c => c.at)))))
    val named = above.filter(c => c.lval == b.lloss)
    val h = lmax(named.map(c => c.lseq))
    val hc = named.filter(c => c.lseq == h).fold(LNONE, (x, c) => c)
    val sign = FAULT != "no-takeover-log-check" and h >= llog.first and (h > llog.last or llog.ents.get(h).uid != hc.uid)
    {
      rev: b.rev + 1, live: b.pos + 1, keys: ks, marks: b.marks, mloss: b.mloss, lloss: b.lloss, puid: b.puid, pt: b.pt,
      cur: NOCUR, sign: if (sign) "log" else "", signSess: "", since: -1, checked: false, epoch0: llog.epoch, rread: Map(),
    }
  action lcrash: bool = all {
    lallowed("crash"),
    lo' = restartedFrom(lb), lb' = { ...lb, rev: lb.rev + 1 },
    le' = lspend("crash"), llog' = llog, lmb' = lmb, lsnap' = lsnap, lg' = lg,
  }
  // envoy_fanout loses its own last writes and stands as before the last declared mailbox loss. The owner key's
  // revision goes back too, so the owner's next batch is refused and it reads its stored state again (4c36c153,
  // point 4); the model takes that sentence as given.
  action lbktLoss: bool = all {
    lallowed("bloss"), lsnap != lb,
    lb' = { ...lsnap, rev: lb.rev + 1 }, lo' = restartedFrom({ ...lsnap, rev: lb.rev }),
    le' = lspend("bloss"), llog' = llog, lmb' = lmb, lsnap' = lsnap, lg' = lg,
  }

  // The live path reads the entry at its place, for every session that is not behind. Fault G2 first needs the check
  // at the round's start.
  action lread: bool =
    val e = llog.ents.get(lo.live)
    val todo = LSESS.filter(s => not(lo.marks.get(s).on))
    all {
      lo.sign == "", lo.cur.todo == Set(), lo.live >= llog.first, lo.live <= llog.last,
      FAULT != "log-check-at-start" or lo.checked,
      lo' =
        if (todo == Set()) { ...lo, live: lo.live + 1, puid: e.uid, pt: e.t, rread: lo.rread.put(lo.live, e.uid) }
        else { ...lo, cur: { seq: lo.live, uid: e.uid, t: e.t, todo: todo }, rread: lo.rread.put(lo.live, e.uid) },
      le' = le, llog' = llog, lmb' = lmb, lb' = lb, lsnap' = lsnap, lg' = lg,
    }
  // One session's copy of the entry that the live path read. A refusal at a number above the owner's raises it to
  // that copy (step 3).
  action lappend(s: str): bool =
    val cu = lo.cur
    val nl = llast(s)
    val upper = nl > lo.keys.get(s).num
    val skip = not(upper) and copiedL(lo.keys.get(s), cu.seq)
    val a = appendL(s, cu.seq, cu.uid)
    val done = cu.todo.exclude(Set(s))
    val fin = done == Set()
    val moved = {
      ...lo, since: -1, cur: if (fin) NOCUR else { ...cu, todo: done },
      live: if (fin) cu.seq + 1 else lo.live, puid: if (fin) cu.uid else lo.puid, pt: if (fin) cu.t else lo.pt,
    }
    all {
      lo.sign == "", cu.todo.contains(s),
      upper or skip or a.stores or a.sign or (a.wait and lo.since < 0),
      if (upper) all { lmb' = lmb, lo' = { ...lo, keys: lo.keys.set(s, keyOf(lcopyAt(nl))) } }
      else if (skip) all { lmb' = lmb, lo' = moved }
      else if (a.stores) all {
        lmb' = { last: lmb.last + 1, copies: lmb.copies.union(Set(a.copy)) }, lo' = { ...moved, keys: lo.keys.set(s, keyOf(a.copy)) },
      }
      else if (a.sign) all { lmb' = lmb, lo' = { ...lo, sign: "mbox", signSess: s } }
      else all { lmb' = lmb, lo' = { ...lo, since: le.now } },
      le' = le, llog' = llog, lb' = lb, lsnap' = lsnap, lg' = lg,
    }
  // The read-back copies a behind session's entries from its mark; the mark goes once it reaches the live place.
  action lrb(s: str): bool =
    val mk = lo.marks.get(s)
    val q = mk.from
    val nl = llast(s)
    val upper = nl > lo.keys.get(s).num
    val skip = not(upper) and copiedL(lo.keys.get(s), q)
    val a = appendL(s, q, uidAt(q))
    val advanced = { ...lo, since: -1, marks: lo.marks.set(s, { on: true, from: q + 1 }) }
    all {
      lo.sign == "", mk.on,
      if (q >= lo.live) all { lo.cur.todo == Set(), lmb' = lmb, lo' = { ...lo, marks: lo.marks.set(s, LOFF) } }
      else all {
        q >= llog.first, q <= llog.last,
        upper or skip or a.stores or a.sign or (a.wait and lo.since < 0),
        if (upper) all { lmb' = lmb, lo' = { ...lo, keys: lo.keys.set(s, keyOf(lcopyAt(nl))) } }
        else if (skip) all { lmb' = lmb, lo' = advanced }
        else if (a.stores) all {
          lmb' = { last: lmb.last + 1, copies: lmb.copies.union(Set(a.copy)) }, lo' = { ...advanced, keys: lo.keys.set(s, keyOf(a.copy)) },
        }
        else if (a.sign) all { lmb' = lmb, lo' = { ...lo, sign: "mbox", signSess: s } }
        else all { lmb' = lmb, lo' = { ...lo, since: le.now } },
      },
      le' = le, llog' = llog, lb' = lb, lsnap' = lsnap, lg' = lg,
    }

  // The round's end: after the round's read the owner reads the message at the round's starting place again at the
  // log's leader (the log's sign as edited); another stored time there, or nothing above the first number, means the
  // log lost confirmed writes. Else one batch writes the place, its message's stored time, M, and every key and mark,
  // on the owner key. Fault G2 checks only at the round's start (`lstartRound`).
  action lbatch: bool =
    val p = lb.pos
    // Variant V8 (the repair asked for after lossInsideRoundFinding): the round's read counts only if the log's
    // leader and leader_since are the same as at the round's start; else each number the round read is read again,
    // and another message there, or none, is the log's sign (a round read again with the same messages is the same).
    val moved = FAULT == "leader-since-check" and llog.epoch != lo.epoch0
    val roundLost = moved and lo.rread.keys().exists(q => q > llog.last or llog.ents.get(q).uid != lo.rread.get(q))
    val sign = roundLost or
      (FAULT != "log-check-at-start" and p >= llog.first and (p > llog.last or llog.ents.get(p).uid != lb.puid))
    val np = lo.live - 1
    all {
      lo.sign == "", lo.cur.todo == Set(), lo.rev == lb.rev,
      sign or np != lb.pos or lo.keys != lb.keys or lo.marks != lb.marks,
      if (sign) all { lb' = lb, lo' = { ...lo, sign: "log" }, lg' = lg }
      else all {
        lb' = { ...lb, pos: np, puid: lo.puid, pt: lo.pt, m: lmb.last, keys: lo.keys, marks: lo.marks },
        lo' = { ...lo, checked: false, epoch0: llog.epoch, rread: Map() },
        lg' = { ...written(lg, lo.keys, lb.mloss), passed: lg.passed.union(lpassedUpTo(np)) },
      },
      le' = le, llog' = llog, lmb' = lmb, lsnap' = lsnap,
    }
  action lstartRound: bool =
    val p = lb.pos
    val sign = p >= llog.first and (p > llog.last or llog.ents.get(p).uid != lb.puid)
    all {
      FAULT == "log-check-at-start", lo.sign == "", not(lo.checked),
      lo' = if (sign) { ...lo, sign: "log" } else { ...lo, checked: true },
      le' = le, llog' = llog, lmb' = lmb, lb' = lb, lsnap' = lsnap, lg' = lg,
    }

  // A mailbox loss is declared (INFRA-7180's per-session rule): a new random loss value, written on the condition of
  // the value read; for each session the higher of the stored and the remembered number; a session whose last copy at
  // the leader is not the counted one has lost copies and is behind from its surviving copy's message (from the log's
  // first where none survives or it names another log pair), with its number cut down to that copy. The model reads
  // every session (the surviving end by time only filters which ones). Fault T8C writes a count, not a random value;
  // fault T8D takes the old rule: the slice goes back by time to the last message stored ten minutes before the lost
  // copy was confirmed, and the numbers are cut down, with no session behind.
  action declareMbox: bool =
    val nv = if (FAULT == "loss-count") lb.mloss + 1 else le.vals + 1
    val counted = LSESS.mapBy(s => if (lo.keys.get(s).num >= lb.keys.get(s).num) lo.keys.get(s) else lb.keys.get(s))
    val surv = LSESS.mapBy(s => lcopyAt(llast(s)))
    val harmed = LSESS.filter(s => llast(s) != counted.get(s).num)
    val from = LSESS.mapBy(s => if (surv.get(s) == LNONE or surv.get(s).lval != lo.lloss) llog.first else surv.get(s).lseq + 1)
    val byTime = FAULT == "slice-back-by-time"
    val back = lastBefore(counted.get(lo.signSess).t - TEN)
    val ks = LSESS.mapBy(s => if (byTime or harmed.contains(s)) keyOf(surv.get(s)) else counted.get(s))
    val ms = LSESS.mapBy(s =>
      if (byTime or not(harmed.contains(s))) lo.marks.get(s)
      else if (lo.marks.get(s).on and lo.marks.get(s).from < from.get(s)) lo.marks.get(s)
      else { on: true, from: from.get(s) })
    val live2 = if (byTime) lmin2(lo.live, back + 1) else lo.live
    all {
      lb.mloss == lo.mloss,
      lb' =
        if (byTime) { ...lb, mloss: nv, keys: ks, marks: ms, pos: live2 - 1, puid: uidAt(live2 - 1), pt: tAt(live2 - 1) }
        else { ...lb, mloss: nv, keys: ks, marks: ms },
      lsnap' = lb,
      lo' = {
        ...lo, keys: ks, marks: ms, mloss: nv, live: live2, cur: NOCUR, sign: "", signSess: "", since: -1,
        puid: if (byTime) uidAt(live2 - 1) else lo.puid, pt: if (byTime) tAt(live2 - 1) else lo.pt,
      },
      le' = { ...le, vals: le.vals + 1 },
      lg' = written(lg, ks, nv),
      llog' = llog, lmb' = lmb,
    }
  // The log's loss is declared: a new loss value for the log; the slice's place goes back to the last message stored
  // before the stored time of the message that stood at it, less ten minutes (with no time, the log's first message),
  // and each behind mark goes back the same way. Messages copied before are copied again under the new pair.
  action declareLog: bool =
    val nv = le.vals + 1
    val back = lastBefore(lb.pt - TEN)
    val ms = LSESS.mapBy(s => if (lo.marks.get(s).on and lo.marks.get(s).from > back + 1) { on: true, from: back + 1 } else lo.marks.get(s))
    all {
      lb' = { ...lb, lloss: nv, pos: back, puid: uidAt(back), pt: tAt(back), marks: ms },
      lo' = {
        ...lo, lloss: nv, live: back + 1, marks: ms, puid: uidAt(back), pt: tAt(back), cur: NOCUR, sign: "", since: -1,
        checked: true, epoch0: llog.epoch, rread: Map(),
      },
      le' = { ...le, vals: le.vals + 1 },
      lsnap' = lsnap, lg' = lg, llog' = llog, lmb' = lmb,
    }
  action ldeclare: bool = all { lo.sign != "", lo.rev == lb.rev, if (lo.sign == "mbox") declareMbox else declareLog }

  action lstep: bool = any {
    lpublish,
    nondet d = Set(1, LMIN, TEN).oneOf() ltick(d),
    nondet k = 0.to(lmb.last).oneOf() lmboxLoss(k),
    nondet k = (llog.first - 1).to(llog.last).oneOf() llogLoss(k),
    lbktLoss, lcrash, lread, lbatch, lstartRound, ldeclare,
    nondet s = LSESS.oneOf() any { lappend(s), lrb(s) },
  }

  def owedByMark(s: str, u: int): bool = lb.marks.get(s).on and seqOf(u) >= lb.marks.get(s).from
  def exemptL(s: str, u: int): bool = lg.lost.contains((s, u)) and not(lcopiesOf(s).exists(c => c.at > lg.lossAt))
  // P1 after a loss: each message that a stored place passed, that the log still holds and that the stored place
  // passes now (a loss of envoy_fanout's last writes takes the place back), is held by each session that is to get
  // it, by a copy or by its stored behind mark. The exception: a copy that a mailbox loss took, until a later copy of
  // that session is stored (its next append shows the loss: "No other session's copy can land below a harmed
  // session's place before the owner looks").
  val AtLeastOnceL: bool = lg.passed.forall(u => not(inLog(u)) or seqOf(u) > lb.pos or lg.due.get(u).forall(s =>
    lcopiesOf(s).exists(c => c.uid == u) or owedByMark(s, u) or exemptL(s, u)))
  // "A number is never lowered under one pair, and goes down only with a new one."
  val NumberNeverLowered: bool = not(lg.lowered)
  // Each copy names the session's copy before it.
  val ChainIntactL: bool = LSESS.forall(s =>
    val cs = lcopiesOf(s)
    cs.forall(b =>
      val before = cs.filter(a => a.at < b.at)
      before == Set() or b.prev == lmax(before.map(x => x.at))))

  val mboxLossDeclaredSeen: bool = lb.mloss != 0
  val logLossDeclaredSeen: bool = lb.lloss != 0
}

module wayALossSim {
  import wayALoss.*
  action init = nondet p = LPROFILES.oneOf() linit(p)
  action initMboxLoss = linit("mboxLoss")
  action initLossTwice = linit("lossTwice")
  action initCaughtUp = linit("caughtUp")
  action initLogLoss = linit("logLoss")
  action initLateTakeover = linit("lateTakeover")
  action step = lstep
}

// Scripted runs of module wayALoss.
module wayALossRuns {
  import wayALoss.*

  val lAllHold: bool = AtLeastOnceL and NumberNeverLowered and ChainIntactL
  action round = lread.then(lappend("s1")).then(lappend("s2"))

  // T8: s1's copy of u2 is lost under the same identity, and s2's copy of u2 takes its number. s1's write of u3 is
  // refused; at s1's number stands s2's copy.
  action t8 =
    linit("mboxLoss")
      .then(lpublish).then(round).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(lmboxLoss(2)).then(lappend("s2")).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
  // The per-session rule: s1 is behind from u2, the message after its surviving copy of u1.
  run mboxLossCaseTest =
    t8.then(ldeclare).then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch)
      .expect(lAllHold and mboxLossDeclaredSeen)
  // T8A, today's damage rule, and T8M, the minute rule alone: s1 appends u3 on the refusal's number, naming its own
  // number (s2's copy) before, and u2 stays lost for s1.
  run damageRuleTest = t8.then(lappend("s2")).then(lbatch).expect(not(AtLeastOnceL) and not(ChainIntactL))
  run minuteOnlyTest = t8.then(lappend("s2")).then(lbatch).expect(not(AtLeastOnceL) and not(ChainIntactL))

  // T8C: after the first loss is declared and repaired, a second loss takes envoy_fanout's last writes (its loss value
  // with them) and the mailbox's last copies again. The owner reads its stored state again, s1's write of u3 is
  // refused by s2's copy at s1's number, and a second loss is declared.
  action t8c =
    linit("lossTwice")
      .then(lpublish).then(round).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(lmboxLoss(2)).then(lappend("s2")).then(lbatch)
      .then(lpublish).then(lread).then(lappend("s1"))
      .then(ldeclare).then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch)
      .then(lmboxLoss(3)).then(lbktLoss)
      .then(lread).then(lappend("s1"))
      .then(ldeclare)
  // A random value: the second loss has a pair of its own.
  run lossTwiceCaseTest = t8c.then(lrb("s1")).then(lrb("s1")).then(round).then(lbatch).expect(lAllHold)
  // A count: the second loss writes the first loss's value again, and s1's number goes down under it.
  run lossCountTest = t8c.expect(not(NumberNeverLowered))

  // T8D (INFRA-7180's case): s1 moved here and caught up from u1 and u2, three hours old; two minutes later the
  // mailbox loses its last copies. Nobody writes on, so the sign comes after a minute.
  action t8d =
    linit("caughtUp")
      .then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lbatch)
      .then(ltick(LMIN)).then(lpublish).then(round).then(lbatch)
      .then(ltick(LMIN)).then(lmboxLoss(2))
      .then(lpublish).then(lread).then(lappend("s2")).then(ltick(LMIN)).then(lappend("s2"))
      .then(ldeclare)
  run caughtUpCaseTest =
    t8d.then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lrb("s1")).then(lrb("s2")).then(lrb("s2"))
      .then(round).then(lbatch)
      .expect(lAllHold)
  // The slice goes back ten minutes by time: u1 and u2 lie three hours back, and nobody copies them for s1 again.
  run sliceBackByTimeTest = t8d.then(round).then(round).then(lbatch).expect(not(AtLeastOnceL))

  // T8B: the log loses u2 under the same identity; u3 and u4 take numbers 2 and 3. The live path reads 3, and the
  // round's check of its starting place 2 finds u3 there: the log's sign. The place goes back, and every copy carries
  // the log's loss value, so u3 and u4 are copied under the new pair.
  action t8b =
    linit("logLoss")
      .then(lpublish).then(round).then(lpublish).then(round).then(lbatch)
      .then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(round).then(lbatch).then(ldeclare)
      .then(round).then(round).then(round).then(lbatch)
  run logLossCaseTest = t8b.expect(lAllHold and logLossDeclaredSeen)
  // Without the loss value, u3 at 2 counts as copied by s's copy of u4 at 3, which the old pair's number names.
  run noLogLossValueTest = t8b.expect(not(AtLeastOnceL))

  // G2: the round's check at its start finds u2 at place 2; the log then loses u2, u3 takes number 2, and the round
  // reads u4 at 3 and writes place 3 past u3.
  run checkAtStartTest =
    linit("logLoss")
      .then(lstartRound).then(lpublish).then(round).then(lpublish).then(round).then(lbatch)
      .then(lstartRound).then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(round).then(lbatch)
      .expect(not(AtLeastOnceL))

  // T8E: the owner stores copies for u1 and u2 (log numbers up to 2) and stops before it writes its state; the log
  // loses u2, and u3 and u4 take numbers 2 and 3. The new owner's tail read finds copies naming log number 2, where
  // the log now holds u3: the log's sign.
  action t8e =
    linit("lateTakeover")
      .then(lpublish).then(lpublish).then(round).then(round)
      .then(llogLoss(1)).then(lpublish).then(lpublish)
      .then(lcrash)
  run lateTakeoverCaseTest = t8e.then(ldeclare).then(round).then(round).then(round).then(lbatch).expect(lAllHold)
  // Without the check the new owner skips u3 by the newest-message rule.
  run noTakeoverLogCheckTest = t8e.then(round).then(round).then(round).then(lbatch).expect(not(AtLeastOnceL))

  // A loss inside a round, against the log's sign as edited: the round passes 2 and 3 after its start at place 1; the
  // log loses u3, u4 takes number 3 and u5 number 4, and the round goes on at 4. The check of place 1 after the read
  // finds u1, and the next round's check of place 4 finds u5; u4 at 3 is never read.
  action lossInsideRound =
    linit("logLoss")
      .then(lpublish).then(lpublish).then(lpublish)
      .then(round).then(lbatch).then(round).then(round)
      .then(llogLoss(2)).then(lpublish).then(lpublish)
      .then(round)
  run lossInsideRoundFinding = lossInsideRound.then(lbatch).expect(not(AtLeastOnceL))
  // V8: the leader changed during the round, number 3 now holds u4: the log's sign; the place goes back and u4 is
  // copied.
  run lossInsideRoundRepairTest =
    lossInsideRound.then(lbatch).then(ldeclare).then(round).then(round).then(round).then(round).then(lbatch)
      .expect(lAllHold and logLossDeclaredSeen)
}

// INFRA-6722's privacy rule of 28 December (dispatch://INFRA-7053/comment/87ee31d9-9ed4-47a1-a07d-2ceec4c81bd0), with
// Dispatch's own count (dispatch://INFRA-7053/comment/b72870a9-1ecf-4844-acd5-e4816bdc5684): no message that is written
// after Dispatch shows the project as private reaches a connection without the right to it. A message written before
// may arrive late. Dispatch counts WAIT (1,800 s) on its own monotonic clock from the moment it has read the key as
// stored at the list's leader; at the earliest that is the closing, and after a restore of the list the operator's
// confirmation. A restart of Dispatch starts the count again, later, so it is left out; no NATS time is used. Every
// read of the list is at the leader (`STREAM.MSG.GET`) and takes `synced` with the key; a list without `synced` (after a
// restore, until the operator confirms) is unknown. Each judge (a fan-out slice owner, the read service) judges at
// processing time by its reading of the key; a reading not renewed within UNKNOWN is unknown, and then the judge judges
// nothing that the list decides. The live-push holds are ordinary delays of texts whose messages were written before,
// so they are left out.
// Hangs (dispatch://INFRA-9504/comment/8bea9021-2990-48e5-8249-d62f429d187d): the list's leader may hang whenever it
// still shows the old list, including the first stale window after closing; each wake gives STALE more. A hub may
// hang again in its grace second. The "still" budget bounds hangs, not distinct servers.
module wayAWritten {
  import waFault.*

  // One step of time is one second. The parts, by their names in the draft (v14 line 229, v15) and in the 480 s margin
  // (dispatch://INFRA-7053/comment/9115f590-7c5c-4917-93a3-3de7492e7233).
  pure val LIFE = 600    // natsgrant.MailLoginLife: the hub ends each connection of a judge after 10 minutes,
  pure val CLOCK = 60    // later by a step back of the hub server's clock while the judge signs in;
  pure val CLOSING = 25  // the last writes of a closing connection, rounding, late timers.
  pure val STALL = 240   // A hub server's machine stands still,
  pure val HANG = 155    // or the server hangs until its health check stops it, and then passes on what it holds.
  pure val HOLD = STALL + HANG
  pure val HOLDLONG = 480 // A hub server's hang in profile "threeHangs480", as long as the list's leader's.
  pure val STALE = 20    // A leader without a quorum shows the old key up to and including 20 s after the closing,
  pure val LISTSTILL = 480 // and the list's leader that stood still since before the closing, as long as 8 minutes,
                           // shows it for 20 s after it wakes (v15, dispatch://INFRA-7053/comment/6083b79c-bef5-4c26-a6de-23a654188c35).
  pure val UNKNOWN = 60  // A reading not renewed within 60 s by the judge's monotonic clock is unknown (line 230).
  // The leader-at-closing order's last moment: it wakes and shows the old list; a judge signs in then, its hub's clock
  // stepped back, reads it, stands still with it and judges a message written in its connection's last second. A first
  // hang at the end of the closing's STALE reaches STALE later.
  pure val LAST = LISTSTILL + STALE + LIFE + CLOCK + CLOSING - 1
  // Fault "wait-short" waits until LAST; "wait-two-short" until LAST + HOLD (the leader-at-closing then hub order).
  // "old-count" uses the store's two times: 1,200 s, shortened by a change to a leader whose clock leads.
  pure val WAIT =
    if (FAULT == "wait-short") LAST else if (FAULT == "wait-two-short") LAST + HOLD
    else if (FAULT == "old-count") 1200 else 1800
  // The lead of a new store leader's clock over the old one's that a change of leader may bring (the old count only).
  pure val MAXLEAD = 60
  // Two owners of one slice (a takeover is a new connection of the other one) and the read service.
  pure val JUDGES = Set("r1", "r2", "q")
  pure val HUBS = Set("h1", "h2")
  pure val NOREAD = "none"
  // "still": how many hangs of NATS servers (the list's leader, a hub server) a run has; "short": how many more of at
  // most SHORT, which Dispatch may not see.
  pure val WKEYS = Set("close", "publish", "connect", "lead", "restore", "still", "short")
  // Dispatch's count of hangs (dispatch://INFRA-9504/comment/cba24204-e75c-415c-a854-592624697cd0 with
  // dispatch://INFRA-9504/comment/a0177abf-ca6d-478f-badb-e78179000f50), in the runs that set `rule`. Dispatch asks
  // STREAM.INFO every 2 s, and a server stops being `current` once it has been silent over NOTE s: Dispatch sees a hang
  // at the earliest NOTE + 1 s after it began and at the latest NOTE + 2 s after, and a hang of SHORT s or less may end
  // unseen. Each hang seen during the switch counts, whichever server; each seen hang still going on when the count
  // begins (the closing) or begins again counts as one of that count; at the third the WAIT begins again from that
  // moment. A stretch with no answer would count as all three; that only adds restarts, so it is left out. Fault
  // "late-note": a server stops being `current` once silent over 60 s. Fault "ongoing-not-counted": a hang going on when
  // the count begins or begins again does not count. Fault "servers-not-hangs": the WAIT begins again only once each
  // server (the list's leader and both hubs) was seen silent in the count.
  pure val NOTE = if (FAULT == "late-note") 60 else 10
  pure val SHORT = NOTE + 2
  pure val LIST = "list" // the list's leader, as one of the servers that Dispatch watches
  pure val SERVERS = Set(LIST).union(HUBS)

  // A judge: whether it has a connection, at which hub, when the hub ends it (`end`), and the one second after a hub
  // stood still in which its writes still pass (`grace`); its reading of the key (`lk`: "public", "private" or none)
  // and the time of its own monotonic clock when it took it (`rat`); that clock, which stands still while the judge
  // stands still; and up to which time the messages written have reached it (`rcv`).
  type WJudge = { on: bool, hub: str, end: int, grace: int, lk: str, rat: int, clock: int, still: bool, rcv: int }
  // A hub server: whether it stands still, since when, for at most how long, and whether Dispatch has seen it silent.
  type WHub = { still: bool, from: int, max: int, seen: bool }
  // A message of the project, written at time `t`; `priv`: written once Dispatch's count had reached WAIT; `due`: the
  // moment at which Dispatch's count as it stood at the write shows the project as private (NOEDGE: no count).
  type WMsg = { t: int, priv: bool, due: int }
  // `lead`: how far the clock of the store's current leader runs ahead of real time; the old leader's runs right.
  // `shown`: Dispatch had shown the project as private before a restore of the list; the switch has ended, and a
  // restore does not open it again (b72870a9, point 1: the count starts anew only while the project is "closing").
  type WEnv = {
    profile: str, budget: str -> int, now: int, closed: bool, closedAt: int, keyAt: int, lead: int,
    restored: bool, keyMissing: bool, confirmed: bool, confirmedAt: int, shown: bool,
    // The last moment at which a read can show the old list; whether the list's leader stands still, since when, for
    // at most how long, and whether Dispatch has seen it silent.
    staleUntil: int, listStill: bool, listFrom: int, listMax: int, listSeen: bool,
    // Dispatch's count of hangs: whether the run has it, the hangs counted since the count began, the servers counted
    // (fault "servers-not-hangs" only), and when the WAIT last began again (-1: never).
    rule: bool, hangs: int, silent: Set[str], restartAt: int,
  }
  var wenv: WEnv
  var judges: str -> WJudge
  var hubs: str -> WHub
  var msgs: int -> WMsg
  var nmsg: int
  // Ghost: each judgment by the old list, as (judge, message), and those of a message written after the showing.
  var oldJudged: Set[(str, int)]
  var leaks: Set[(str, int)]

  // "near" and "nearTwo" start at the closing with the list's leader standing still since then; "nearTwo" lets a hub
  // server or the leader stand still once more. The hang profiles, for wstepHangs, have one message and one connection
  // (a leak is one message judged on one connection) and two hangs ("twoHangs"), three ("threeHangs", "threeHangs480"
  // with a hub's hang of HOLDLONG), or two and two more of at most SHORT ("hangsShort").
  // "hangsShort20" is the separate no-answer variant: up to 20 s unseen, two short hangs.
  pure val HANGPROFILES = Set("twoHangs", "threeHangs", "threeHangs480", "hangsShort", "hangsShort20")
  pure def wbudgets(p: str): str -> int =
    WKEYS.mapBy(k =>
      if (k == "restore") (if (p == "restore") 1 else 0)
      else if (k == "still")
        (if (p == "twoStill" or p == "twoHangs" or p == "hangsShort" or p == "hangsShort20") 2
         else if (p == "threeHangs" or p == "threeHangs480") 3 else if (p == "near") 0 else 1)
      else if (k == "short") (if (p == "hangsShort" or p == "hangsShort20") 2 else 0)
      else if (k == "close") (if (p == "near" or p == "nearTwo") 0 else 1)
      else if (k == "lead") (if (FAULT == "old-count" and p != "near" and p != "nearTwo") 1 else 0)
      else if (HANGPROFILES.contains(p)) 1
      else 6)
  def wallowed(k: str): bool = wenv.budget.get(k) > 0
  def wspend(k: str): WEnv = { ...wenv, budget: wenv.budget.set(k, wenv.budget.get(k) - 1) }
  def storeNow: int = wenv.now + wenv.lead
  // The count begins at the closing, after a restore at the operator's confirmation, and again at each third hang.
  def countFrom: int =
    val start = if (wenv.restored and wenv.confirmedAt > wenv.closedAt) wenv.confirmedAt else wenv.closedAt
    if (wenv.restartAt > start) wenv.restartAt else start
  // Dispatch shows the project as private once its count reaches WAIT; after a restore during the switch, only once the
  // operator has confirmed. The worst case: Dispatch reads the key as stored at once, and a pass of Dispatch at each
  // moment.
  def shownNow: bool = wenv.shown or (wenv.closed and (not(wenv.restored) or wenv.confirmed) and
    (if (FAULT == "old-count") storeNow - wenv.keyAt >= WAIT else wenv.now - countFrom >= WAIT))
  // The moment at which Dispatch's count as it stands shows the project as private (NOEDGE: no count runs).
  def dueNow: int =
    if (wenv.closed and not(wenv.restored and not(wenv.confirmed)))
      (if (FAULT == "old-count") wenv.keyAt + WAIT - wenv.lead else countFrom + WAIT)
    else NOEDGE
  def hubHold: int = if (wenv.profile == "threeHangs480") HOLDLONG else HOLD
  // INFRA-9504 c666bf96: 10 s until not current plus up to 10 s without an answer may leave a hang unseen.
  def unseenLimit: int = if (wenv.profile == "hangsShort20") 20 else SHORT
  def hanging(s: str): bool = if (s == LIST) wenv.listStill else hubs.get(s).still
  def hangFrom(s: str): int = if (s == LIST) wenv.listFrom else hubs.get(s).from
  def seen(s: str): bool = if (s == LIST) wenv.listSeen else hubs.get(s).seen
  // What a read of the list can show: unknown after a restore or a lost quorum until the operator confirms (the key
  // `synced` is gone, b72870a9 point 4); the old list from a leader without a quorum, or from the list's leader that
  // stood still and woke. A judge reads at the stream's leader; fault "direct-get" lets it renew its reading from a
  // follower that lags, which can still show the old list. Fault "no-synced" (item 12) reads the restored list without
  // `synced` as it is: without the key, the project is public.
  def outcomes: Set[str] =
    if (wenv.restored and not(wenv.confirmed))
      (if (FAULT == "no-synced") (if (wenv.keyMissing) Set("public") else Set("private")) else Set(NOREAD))
    else if (not(wenv.closed)) Set("public")
    else if (wenv.now <= wenv.staleUntil or FAULT == "direct-get") Set("public", "private")
    else Set("private")
  def connAlive(j: str): bool =
    val me = judges.get(j)
    me.on and not(hubs.get(me.hub).still) and (wenv.now < me.end or wenv.now <= me.grace)
  // Whether j's connection at hub h was alive when h stopped: before its end, or in the second after h resumed from an
  // earlier stand-still.
  def aliveWhenStopped(j: str, h: str): bool =
    val me = judges.get(j)
    me.on and me.hub == h and (hubs.get(h).from < me.end or hubs.get(h).from <= me.grace)
  // A write passes on a live connection, or into a hub that stands still and stopped while the connection was alive:
  // it passes the write on when it resumes.
  def canPass(j: str): bool = connAlive(j) or (hubs.get(judges.get(j).hub).still and aliveWhenStopped(j, judges.get(j).hub))
  // Fault "never-ages": a reading counts however old it is.
  def readingValid(j: str): bool =
    val me = judges.get(j)
    me.lk != NOREAD and (FAULT == "never-ages" or me.clock - me.rat < UNKNOWN)
  action wkeepJudges: bool = all { judges' = judges, hubs' = hubs, msgs' = msgs, nmsg' = nmsg }
  action wkeepGhost: bool = all { oldJudged' = oldJudged, leaks' = leaks }

  pure def wenv0(p: str, r: bool): WEnv = {
    profile: p, budget: wbudgets(p), now: 0, closed: false, closedAt: 0, keyAt: 0, lead: 0,
    restored: false, keyMissing: false, confirmed: false, confirmedAt: 0, shown: false,
    staleUntil: -1, listStill: false, listFrom: 0, listMax: LISTSTILL, listSeen: false,
    rule: r, hangs: 0, silent: Set(), restartAt: -1,
  }
  // Profile p, with Dispatch's count of hangs if r.
  action winitRule(p: str, r: bool): bool = all {
    wenv' = if (p == "near" or p == "nearTwo")
        { ...wenv0(p, r), closed: true, staleUntil: STALE, listStill: true }
      else wenv0(p, r),
    judges' = JUDGES.mapBy(j => { on: false, hub: "h1", end: 0, grace: -1, lk: NOREAD, rat: 0, clock: 0, still: false, rcv: -1 }),
    hubs' = HUBS.mapBy(h => { still: false, from: 0, max: HOLD, seen: false }),
    msgs' = Map(), nmsg' = 0, oldJudged' = Set(), leaks' = Set(),
  }
  action winitWith(p: str): bool = winitRule(p, false)

  // Time passes, and each judge's monotonic clock with it, but not while the judge stands still; with `held`, every
  // judge stands still through it and comes back at its end. Each server stands still at most its hang's `max`; with
  // the rule, a hang that Dispatch has not seen lasts past its NOTE + 2nd second only once Dispatch has seen it.
  action wtickBy(d: int, held: bool): bool = all {
    d > 0, HUBS.forall(h => not(hubs.get(h).still) or wenv.now + d <= hubs.get(h).from + hubs.get(h).max),
    not(wenv.listStill) or wenv.now + d <= wenv.listFrom + wenv.listMax,
    not(wenv.rule) or SERVERS.forall(s => not(hanging(s)) or seen(s) or wenv.now + d <= hangFrom(s) + unseenLimit),
    wenv' = { ...wenv, now: wenv.now + d },
    judges' = if (held) judges else JUDGES.mapBy(j => val me = judges.get(j) if (me.still) me else { ...me, clock: me.clock + d }),
    hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action wtick(d: int): bool = wtickBy(d, false)
  // Dispatch closes the project: the store's leader stores the key at its own time. Dispatch's count begins, and each
  // hang that Dispatch sees going on counts.
  action wclose: bool =
    val on = if (FAULT == "ongoing-not-counted") Set() else SERVERS.filter(s => hanging(s) and seen(s))
    all {
      wallowed("close"),
      wenv' = { ...wspend("close"), closed: true, closedAt: wenv.now, keyAt: storeNow, staleUntil: wenv.now + STALE,
        hangs: on.size(), silent: if (FAULT == "servers-not-hangs") on else Set() },
      wkeepJudges, wkeepGhost,
    }
  // The list's leader may hang while it still shows the old list, also in the first STALE after the closing; a hang of
  // budget "short" lasts at most SHORT. Each wake gives STALE more.
  action listStillFor(k: str): bool = all {
    wallowed(k), not(wenv.listStill),
    not(wenv.closed) or wenv.now <= wenv.staleUntil,
    wenv' = { ...wspend(k), listStill: true, listFrom: wenv.now, listMax: if (k == "short") unseenLimit else LISTSTILL,
      listSeen: false },
    wkeepJudges, wkeepGhost,
  }
  action listStill: bool = listStillFor("still")
  // A wake (and a hub's resume) clears what only its hang used, so that a search does not tell states apart by it.
  action listWake: bool = all {
    wenv.listStill,
    wenv' = { ...wenv, listStill: false, listFrom: 0, listMax: LISTSTILL, listSeen: false,
      staleUntil: if (wenv.closed and wenv.now + STALE > wenv.staleUntil) wenv.now + STALE else wenv.staleUntil },
    wkeepJudges, wkeepGhost,
  }
  action wpublish: bool = all {
    wallowed("publish"),
    msgs' = msgs.put(nmsg, { t: wenv.now, priv: shownNow, due: dueNow }), nmsg' = nmsg + 1,
    wenv' = wspend("publish"), judges' = judges, hubs' = hubs, wkeepGhost,
  }
  // The store's leader changes to a server whose clock leads by `l` seconds.
  action leaderChange(l: int): bool = all { wallowed("lead"), wenv' = { ...wspend("lead"), lead: l }, wkeepJudges, wkeepGhost }
  // A restore of the list (or the recovery after a lost quorum) during the wait or after it: the key comes back with its
  // time, or is missing if the backup is from before the closing. The list is unknown until the operator has confirmed
  // which projects are private; he then writes the `confirmed` key and adds a missing key.
  action wrestore(missing: bool): bool = all {
    wallowed("restore"), wenv.closed,
    wenv' = { ...wspend("restore"), restored: true, keyMissing: missing, confirmed: false, shown: shownNow },
    wkeepJudges, wkeepGhost,
  }
  action wconfirm: bool = all {
    wenv.restored, not(wenv.confirmed),
    wenv' = { ...wenv, confirmed: true, confirmedAt: wenv.now, keyAt: if (wenv.keyMissing) storeNow else wenv.keyAt },
    wkeepJudges, wkeepGhost,
  }

  // A new connection of a judge (its start, a takeover, a reconnect) at hub h, whose clock may have stepped back by
  // `step` while the judge signed in. The judge reads the list on it before it judges anything; fault "list-carried"
  // keeps the reading of the connection before.
  action connect(j: str, h: str, step: int): bool =
    val me = judges.get(j)
    all {
      wallowed("connect"), not(me.still), not(hubs.get(h).still),
      judges' = judges.set(j, {
        ...me, on: true, hub: h, end: wenv.now + LIFE + step + CLOSING, grace: -1,
        lk: if (FAULT == "list-carried") me.lk else NOREAD,
      }),
      wenv' = wspend("connect"), hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  // The judge reads the list at its stream's leader, on its live connection.
  action readListAs(j: str, v: str): bool =
    val me = judges.get(j)
    all {
      not(me.still), connAlive(j), outcomes.contains(v),
      judges' = judges.set(j, { ...me, lk: v, rat: me.clock }),
      wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  action readList(j: str): bool = nondet v = outcomes.oneOf() readListAs(j, v)
  // The searches' sign-in: a new connection of j at h on which j reads v at once.
  action connectRead(j: str, h: str, step: int, v: str): bool =
    val me = judges.get(j)
    all {
      wallowed("connect"), not(me.still), not(hubs.get(h).still), outcomes.contains(v),
      judges' = judges.set(j, { ...me, on: true, hub: h, end: wenv.now + LIFE + step + CLOSING, grace: -1, lk: v, rat: me.clock }),
      wenv' = wspend("connect"), hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  // The hub passes on to the judge each message written so far.
  action deliver(j: str): bool = all {
    connAlive(j),
    judges' = judges.set(j, { ...judges.get(j), rcv: wenv.now }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  // The judge judges message u at processing time by its reading. With an unknown reading it judges nothing (fan-out
  // waits before the message, a read says "try again"). The text goes out only if its write passes on the connection on
  // which it was judged.
  action judgeMsg(j: str, u: int): bool =
    val me = judges.get(j)
    val m = msgs.get(u)
    all {
      not(me.still), m.t <= me.rcv, readingValid(j), canPass(j),
      oldJudged' = if (me.lk == "public") oldJudged.union(Set((j, u))) else oldJudged,
      leaks' = if (me.lk == "public" and m.priv) leaks.union(Set((j, u))) else leaks,
      wenv' = wenv, wkeepJudges,
    }
  // The searches' message on a live connection: it is written, and j takes it and judges it at once.
  action publishJudged(j: str): bool =
    val me = judges.get(j)
    all {
      wallowed("publish"), not(me.still), connAlive(j), readingValid(j),
      msgs' = msgs.put(nmsg, { t: wenv.now, priv: shownNow, due: dueNow }), nmsg' = nmsg + 1,
      judges' = judges.set(j, { ...me, rcv: wenv.now }),
      oldJudged' = if (me.lk == "public") oldJudged.union(Set((j, nmsg))) else oldJudged,
      leaks' = if (me.lk == "public" and shownNow) leaks.union(Set((j, nmsg))) else leaks,
      wenv' = wspend("publish"), hubs' = hubs,
    }
  // A judge stands still, and its monotonic clock with it (the worst case: a machine that is paused), holding its
  // reading and its connection; then it comes back.
  action standStill(j: str): bool = all {
    not(judges.get(j).still),
    judges' = judges.set(j, { ...judges.get(j), still: true }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action comeBack(j: str): bool = all {
    judges.get(j).still,
    judges' = judges.set(j, { ...judges.get(j), still: false }),
    wenv' = wenv, hubs' = hubs, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  // A hub server stands still, at any time, also again in the second after it resumed; a hang of budget "short" lasts
  // at most SHORT.
  action hubStillFor(h: str, k: str): bool = all {
    wallowed(k), not(hubs.get(h).still),
    hubs' = hubs.set(h, { still: true, from: wenv.now, max: if (k == "short") unseenLimit else hubHold, seen: false }),
    wenv' = wspend(k), judges' = judges, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
  }
  action hubStill(h: str): bool = hubStillFor(h, "still")
  // When it resumes, it passes on what it holds, both ways, for each connection that was alive when it stopped: also
  // the messages written while it stood still. In that second it still passes the writes of those connections before
  // its timers end the ones whose end has passed: the race that the draft's 8 minutes cover.
  action hubResume(h: str): bool =
    val hb = hubs.get(h)
    all {
      hb.still,
      hubs' = hubs.set(h, { still: false, from: 0, max: HOLD, seen: false }),
      judges' = JUDGES.mapBy(j => val me = judges.get(j)
        if (aliveWhenStopped(j, h)) { ...me, rcv: wenv.now, grace: wenv.now } else me),
      wenv' = wenv, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }
  // Dispatch sees that server s, which hangs, is no longer `current`. During the switch the hang counts; at the third
  // the WAIT begins again now, and each seen hang still going on counts as one of the new count.
  action notice(s: str): bool =
    val counting = wenv.closed and not(shownNow)
    val sv = wenv.silent.union(Set(s))
    val again = counting and (if (FAULT == "servers-not-hangs") sv == SERVERS else wenv.hangs + 1 >= 3)
    val first = if (FAULT == "ongoing-not-counted") Set() else SERVERS.filter(x => hanging(x) and (seen(x) or x == s))
    all {
      wenv.rule, hanging(s), not(seen(s)), wenv.now >= hangFrom(s) + NOTE + 1,
      wenv' = { ...wenv, listSeen: wenv.listSeen or s == LIST,
        hangs: if (again) first.size() else if (counting) wenv.hangs + 1 else wenv.hangs,
        silent: if (FAULT != "servers-not-hangs") Set() else if (again) first else if (counting) sv else wenv.silent,
        restartAt: if (again) wenv.now else wenv.restartAt },
      hubs' = if (s == LIST) hubs else hubs.set(s, { ...hubs.get(s), seen: true }),
      judges' = judges, msgs' = msgs, nmsg' = nmsg, wkeepGhost,
    }

  action wstep: bool = any {
    nondet d = Set(1, 10, STALE, UNKNOWN - 1, UNKNOWN, 2 * UNKNOWN, HOLD, LIFE).oneOf() wtick(d),
    wclose, wpublish, wconfirm, listWake,
    nondet k = Set("still", "short").oneOf() listStillFor(k),
    nondet s = SERVERS.oneOf() notice(s),
    nondet l = Set(MAXLEAD / 2, MAXLEAD).oneOf() leaderChange(l),
    nondet b = Set(false, true).oneOf() wrestore(b),
    nondet j = JUDGES.oneOf() any {
      nondet h = HUBS.oneOf() nondet st = Set(0, CLOCK).oneOf() connect(j, h, st),
      readList(j), deliver(j), standStill(j), comeBack(j),
      all { nmsg > 0, nondet u = 0.to(nmsg - 1).oneOf() judgeMsg(j, u) },
    },
    nondet h = HUBS.oneOf() any { nondet k = Set("still", "short").oneOf() hubStillFor(h, k), hubResume(h) },
  }

  // Timer edges: a server's hang end, the last stale second, each connection's last second, Dispatch's showing, and
  // the seconds in which Dispatch may see a hang it has not seen yet; with `full`, also the second after the stale
  // window, each connection's end, and each reading's last valid second for a running judge.
  def timerEdges(full: bool): Set[int] =
    val on = JUDGES.filter(j => judges.get(j).on)
    val unseen = if (wenv.rule) SERVERS.filter(s => hanging(s) and not(seen(s))) else Set()
    Set(
      if (wenv.listStill) wenv.listFrom + wenv.listMax else -1,
      wenv.staleUntil,
      if (dueNow == NOEDGE) -1 else dueNow,
    ).union(on.map(j => judges.get(j).end - 1))
      .union(if (full) Set(wenv.staleUntil + 1).union(on.map(j => judges.get(j).end))
        .union(JUDGES.filter(j => judges.get(j).lk != NOREAD and not(judges.get(j).still))
          .map(j => wenv.now + UNKNOWN - 1 - (judges.get(j).clock - judges.get(j).rat))) else Set())
      .union(HUBS.filter(h => hubs.get(h).still).map(h => hubs.get(h).from + hubs.get(h).max))
      .union(unseen.map(s => hangFrom(s) + NOTE + 1)).union(unseen.map(s => hangFrom(s) + unseenLimit))
      .map(t => t - wenv.now).filter(d => d > 0)
  def edges: Set[int] = timerEdges(true)
  // The step to the next such moment, never past one.
  def nextEdge(full: bool): Set[int] =
    val es = timerEdges(full)
    if (es == Set()) Set() else Set(es.fold(NOEDGE, (a, x) => if (x < a) x else a))
  // Time moves by one second or to the next such moment.
  action wstepEdges: bool = any {
    nondet d = Set(1).union(nextEdge(true)).oneOf() wtick(d),
    wpublish, listWake, listStill,
    nondet j = JUDGES.oneOf() any {
      nondet h = HUBS.oneOf() nondet st = Set(0, CLOCK).oneOf() connect(j, h, st),
      readList(j), deliver(j), standStill(j), comeBack(j),
      all { nmsg > 0, nondet u = 0.to(nmsg - 1).oneOf() judgeMsg(j, u) },
    },
    nondet h = HUBS.oneOf() any { hubStill(h), hubResume(h) },
  }
  // The search of the hang profiles, with time moving by one of `times`. One judge, r1, acts, on h1, and only h1 and
  // the list's leader hang: judges act neither on each other nor on the servers, the hubs are alike, and a hang of a
  // hub without r1's connection only adds to Dispatch's count. So does a hang of the leader after r1 has signed in, and
  // one of h1 that cannot hold r1's connection past its end. r1 stands still whenever time passes, so its reading
  // never ages, which covers each order of its stand-stills. It signs in only while the leader can show the old list,
  // on a hub whose clock stepped back by CLOCK, and reads the old list at once (a later end allows all that an earlier
  // one does, and a later reading needs a later sign-in). A message is written only while r1 can take it, and r1
  // judges it as soon as it reaches it: a later message is no less after the showing, and a later judgment changes
  // nothing. So each choice left out makes no leak and no later old judgment that these do not. The search ends at
  // r1's judgment: with one message, nothing after it changes what the search measures.
  def holdsR1(k: str): bool =
    val me = judges.get("r1")
    val longest = if (k == "short") unseenLimit else hubHold
    me.on and me.hub == "h1" and ((wenv.now < me.end and wenv.now + longest >= me.end) or wenv.now <= me.grace)
  action wstepHangsBy(times: Set[int]): bool = all {
    oldJudged == Set(),
    any {
      nondet d = times.oneOf() wtickBy(d, true),
      wclose, listWake, hubResume("h1"),
      nondet k = Set("still", "short").oneOf() any {
        all { not(judges.get("r1").on), listStillFor(k) },
        all { holdsR1(k), hubStillFor("h1", k) },
      },
      nondet s = Set(LIST, "h1").oneOf() notice(s),
      connectRead("r1", "h1", CLOCK, "public"),
      publishJudged("r1"),
      all { judges.get("r1").lk == "public", hubs.get("h1").still, aliveWhenStopped("r1", "h1"), wpublish },
      all { nmsg > 0, judgeMsg("r1", nmsg - 1) },
    },
  }
  // For the simulator: by one second or to the next timer's edge, as wstepEdges.
  action wstepHangs: bool = wstepHangsBy(Set(1).union(nextEdge(true)))
  // For TLC: to any of those moments that time can reach (`wtickBy` stops it at each hang's end and at each second by
  // which Dispatch must have seen a hang), so that the search of every order of events on those moments ends.
  action wstepHangsTlc: bool = wstepHangsBy(timerEdges(false))
  pure val NOEDGE = 1000000

  // The decided rule: no message written after Dispatch shows the project as private reaches a connection without the
  // right to it.
  val WrittenSecrecy: bool = leaks == Set()
  // How long after the closing the latest message was written that a judge judged by the old list (-1: none).
  def oldLatest: int = oldJudged.fold(-1, (a, p) =>
    val t = msgs.get(p._2).t - wenv.closedAt
    if (wenv.closed and t > a) t else a)
  val oldLateSeen: bool = oldLatest >= LIFE
  val restoreSeen: bool = wenv.confirmed and oldJudged != Set()
  // Reach probes for the leader-at-closing orders: LAST for its one hang, LAST + HOLD for it then the hub.
  // Repeated leader hangs can exceed these probes; the maximum probes below cover every order.
  val OldBeforeLast: bool = oldLatest < LAST
  val OldNotAfterLast: bool = oldLatest <= LAST
  val OldBeforeTwo: bool = oldLatest < LAST + HOLD
  val OldNotAfterTwo: bool = oldLatest <= LAST + HOLD
  val OldBefore1700: bool = oldLatest < 1700
  // How long before Dispatch's count, as it stood at the write, would have shown the project as private the message was
  // written that a judge judged by the old list with the least such time (NOEDGE: none); 0 or less for a leak.
  def oldSlack: int = oldJudged.fold(NOEDGE, (a, p) => val m = msgs.get(p._2) if (m.due - m.t < a) m.due - m.t else a)
  // Maxima: the leader hangs first at the end of the closing's STALE and again at the end of each wake's STALE.
  // A judge signs in at the end of the last and judges a message written in its connection's last second.
  // Two hangs: 1,704 s; three: 2,204 s; two long and two unseen SHORT hangs: 1,768 s.
  // With "late-note", two seen and one unseen 62-s hang reach 1,786 s, leaving 14 s.
  pure val TWOLAST = LAST + LISTSTILL + 2 * STALE
  pure val THREELAST = TWOLAST + LISTSTILL + STALE
  pure val UNSEENLAST = TWOLAST + 2 * (SHORT + STALE)
  pure val LATESLACK = WAIT - (TWOLAST + SHORT + STALE)
  val OldBeforeTwoHangs: bool = oldLatest < TWOLAST
  val OldNotAfterTwoHangs: bool = oldLatest <= TWOLAST
  val OldBeforeThree: bool = oldLatest < THREELAST
  val OldNotAfterThree: bool = oldLatest <= THREELAST
  val OldBeforeUnseen: bool = oldLatest < UNSEENLAST
  val OldNotAfterUnseen: bool = oldLatest <= UNSEENLAST
  val SlackAboveLate: bool = oldSlack > LATESLACK
  val SlackNotBelowLate: bool = oldSlack >= LATESLACK
  // Every property and probe of the hang profiles, named so that TLC's modules compile them.
  val hangChecks: bool = WrittenSecrecy and OldBeforeTwoHangs and OldNotAfterTwoHangs and OldBeforeThree and
    OldNotAfterThree and OldBeforeUnseen and OldNotAfterUnseen and SlackAboveLate and SlackNotBelowLate and
    OldBeforeTwo and OldNotAfterTwo and OldBefore1700
}

module wayAWrittenSim {
  import wayAWritten.*
  action init = winitWith("written")
  action initWritten = winitWith("written")
  action initRestore = winitWith("restore")
  action initTwoStill = winitWith("twoStill")
  action step = wstep
}

// The edge-driven search of module wayAWritten: it starts at the closing with the list's leader standing still since
// then, and time moves by one second or to the next timer's edge. In "nearTwo" the leader may stand still again.
module wayAWrittenNear {
  import wayAWritten.*
  action init = winitWith("near")
  action initNear = winitWith("near")
  action initNearTwo = winitWith("nearTwo")
  action step = wstepEdges
}

// Scripted runs of module wayAWritten. The closing is at C. On a fault's copy each fault's run passes; on the form it
// fails, and each case run (`...CaseTest`) and finding passes.
module wayAWrittenRuns {
  import wayAWritten.*
  pure val C = 100
  // The latest message that a judge that stood still judges by the old list when the one NATS server that stands
  // still is its hub (the stale leader's 20 s, the connection, and the hub's HOLD).
  pure val HUBLAST = STALE + LIFE + CLOCK + CLOSING + HOLD - 1

  // r1 signs in 20 s after the closing on a hub whose clock stepped back 60 s, and reads the list from a leader without
  // a quorum, which still shows the project as public. It stands still with its clock, holding its reading and its
  // connection. Under the old count the store's leader changed at the closing to one whose clock leads by `l`.
  action leadBy(l: int): bool = if (l == 0) all { wenv' = wenv, wkeepJudges, wkeepGhost } else leaderChange(l)
  action oldOwnerIn(p: str, l: int): bool =
    winitWith(p)
      .then(wtick(C)).then(wclose).then(leadBy(l))
      .then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(standStill("r1"))
  action oldOwner(l: int): bool = oldOwnerIn("written", l)
  // r1's hub stands still from the connection's last second for HOLD. A message is written in the second it resumes; the
  // hub passes it on to r1 with what it holds; r1 comes back, judges it by the old list, and the hub still passes on the
  // copy. The message is written HUBLAST (1,099 s) after the closing.
  action fromLastSecond: bool =
    wtick(LIFE + CLOCK + CLOSING - 1).then(hubStill("h1")).then(wtick(HOLD))
  action latestOld(l: int): bool =
    oldOwner(l).then(fromLastSecond).then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))

  // v15's case (c): the list's leader stands still from the closing for LISTSTILL, wakes and shows the old list for
  // STALE; r1 signs in at the end of that, on a hub whose clock stepped back by `step`, reads the old list and stands
  // still with it. A message is written in its connection's last second; r1 comes back and judges it by the old list.
  action listLeaderOld(p: str, step: int, l: int): bool =
    winitWith(p)
      .then(wtick(C)).then(listStill).then(wclose).then(leadBy(l)).then(wtick(LISTSTILL)).then(listWake)
      .then(wtick(STALE)).then(connect("r1", "h1", step)).then(readListAs("r1", "public")).then(standStill("r1"))
  action listLeaderLatest(step: int, l: int): bool =
    listLeaderOld("written", step, l).then(wtick(LIFE + step + CLOSING - 1)).then(wpublish).then(deliver("r1"))
      .then(comeBack("r1")).then(judgeMsg("r1", 0))
  // v15's case as it stands (480 + 20 + 600, with the 25 s of a closing connection): it holds.
  run listLeaderCaseTest =
    listLeaderLatest(0, 0).expect(WrittenSecrecy and oldLatest == LISTSTILL + STALE + LIFE + CLOSING - 1)
  // LAST (1,184 s): the leader-at-closing order with the hub's clock step at r1's sign-in. It holds.
  run lastMomentCaseTest = listLeaderLatest(CLOCK, 0).expect(WrittenSecrecy and oldLatest == LAST)
  // One second later the hub has ended r1's connection: nothing more reaches r1, and no write of it passes.
  run lastMomentOneLaterCaseTest =
    listLeaderOld("written", CLOCK, 0).then(wtick(LIFE + CLOCK + CLOSING)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)
  // With the leader hanging at closing and r1's hub hanging in the connection's last second, the old list is in use up
  // to LAST + HOLD (1,579 s). This scripted control holds against 1,800 s; fault "wait-two-short" (WS5) waits one step
  // less.
  action twoStillLatest =
    listLeaderOld("twoStill", CLOCK, 0).then(wtick(LIFE + CLOCK + CLOSING - 1)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
  run twoStillCaseTest = twoStillLatest.expect(WrittenSecrecy and oldLatest == LAST + HOLD)
  run twoStillWaitShortTest = twoStillLatest.expect(not(WrittenSecrecy))

  // Questions 1 and 2 with the hub as the server that stands still: a second owner that stood still and comes back
  // judges by the old list a message written HUBLAST after the closing.
  run writtenLatestCaseTest = latestOld(0).expect(WrittenSecrecy and oldLatest == HUBLAST)
  // The same with the other owner's takeover: r2 signs in and reads the list after the stale window.
  run secondOwnerCaseTest =
    oldOwner(0)
      .then(wtick(STALE)).then(connect("r2", "h2", 0)).then(readListAs("r2", "private"))
      .then(wtick(LIFE + CLOCK + CLOSING - 1 - STALE)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST)
  // One second later the hub has ended r1's connection: nothing more reaches r1, and no write of it passes.
  run writtenOneLaterCaseTest =
    oldOwner(0).then(fromLastSecond).then(hubResume("h1")).then(wtick(1)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)
  // Judges that do not stand still: r1 reads the old list in the last stale second and judges by it while the reading is
  // younger than UNKNOWN; the latest message so judged is written 79 s after the closing. A second later the reading is
  // unknown.
  action honestOld(d: int): bool =
    winitWith("written")
      .then(wtick(C)).then(wclose).then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(wtick(d)).then(wpublish).then(deliver("r1"))
  run honestLatestCaseTest = honestOld(UNKNOWN - 1).then(judgeMsg("r1", 0))
    .expect(WrittenSecrecy and oldLatest == STALE + UNKNOWN - 1)
  run honestOneLaterCaseTest = honestOld(UNKNOWN).expect(not(readingValid("r1")))

  // The old count (fault "old-count", WS6) by the store's two times: a new leader whose clock leads by 60 s shortens it
  // enough for the last moment's message to count as written after the showing. Dispatch's own count uses no NATS time.
  run oldCountLeadTest = listLeaderLatest(CLOCK, MAXLEAD).expect(not(WrittenSecrecy))

  // A restore of the list 300 s after the closing, the key's time kept; the operator confirms 100 s later. Readings in
  // between are unknown, and Dispatch counts from the `confirmed` key's time: a message written WAIT after the
  // confirmation counts as written after the showing, one a second earlier does not.
  run restoreCaseTest =
    oldOwnerIn("restore", 0)
      .then(wtick(300 - STALE)).then(wrestore(false)).then(connect("r2", "h2", 0)).then(readListAs("r2", NOREAD))
      .then(wtick(100)).then(wconfirm).then(readListAs("r2", "private"))
      .then(wtick(WAIT - 1)).then(wpublish).then(wtick(1)).then(wpublish)
      .expect(WrittenSecrecy and countFrom == C + 400 and not(msgs.get(0).priv) and msgs.get(1).priv)
  // The latest case of r1 with that restore during the wait.
  run restoreLatestCaseTest =
    oldOwnerIn("restore", 0)
      .then(wtick(300 - STALE)).then(wrestore(true)).then(wtick(100)).then(wconfirm)
      .then(wtick(LIFE + CLOCK + CLOSING - 1 - (300 - STALE) - 100)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST and countFrom == C + 400)
  // Item 12, a loss of envoy_private_projects after the switch has ended: the list comes back from a backup from before
  // the closing, without the key. Dispatch still shows the project as private; until the operator confirms, r1's
  // reading on a new connection is unknown and it judges nothing.
  action lostAfterShowing(v: str): bool =
    winitWith("restore")
      .then(wtick(C)).then(wclose).then(wtick(WAIT)).then(wrestore(true))
      .then(connect("r1", "h1", 0)).then(readListAs("r1", v)).then(wpublish).then(deliver("r1"))
  run lostAfterShowingCaseTest =
    lostAfterShowing(NOREAD).expect(WrittenSecrecy and shownNow and msgs.get(0).priv and not(readingValid("r1")))
  // Fault "no-synced" (WS7): the restored list is read without `synced`, as it is; the project, without its key, is
  // public, and r1 judges by that a message written after the showing.
  run noSyncedTest = lostAfterShowing("public").then(judgeMsg("r1", 0)).expect(not(WrittenSecrecy))

  // Fault "wait-short": a wait one step below the last moment; the message written LAST after the closing counts as
  // written after the showing.
  run waitShortTest = listLeaderLatest(CLOCK, 0).expect(not(WrittenSecrecy))
  // Fault "list-carried": r1 comes back in each connection's last second, signs in again and keeps its old reading;
  // standing still again, it judges by the old list a message written WAIT after the closing on its third connection.
  run listCarriedTest =
    oldOwner(0)
      .then(wtick(LIFE + CLOCK + CLOSING - 1)).then(comeBack("r1")).then(connect("r1", "h1", CLOCK)).then(standStill("r1"))
      .then(wtick(LIFE + CLOCK + CLOSING - 1)).then(comeBack("r1")).then(connect("r1", "h1", CLOCK)).then(standStill("r1"))
      .then(wtick(WAIT - 2 * (LIFE + CLOCK + CLOSING - 1) - STALE)).then(wpublish).then(deliver("r1"))
      .then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(not(WrittenSecrecy))
  // Fault "never-ages" cannot break WrittenSecrecy: a judge that never stands still judges by the old list as long as
  // its connection passes its writes, which is as long as a judge that stood still, and the wait covers that. This run
  // shows the fault's effect: on the form the judgment is refused, the reading being unknown.
  run neverAgesTest =
    winitWith("written")
      .then(wtick(C)).then(wclose).then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(fromLastSecond).then(wpublish).then(hubResume("h1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST)
  // Fault "direct-get" (WS4): a judge reads the list by a direct get from a follower that lags, which still shows the
  // old list. r1, on a connection that starts after the showing, reads it so and judges by it a message written then.
  run directGetTest =
    winitWith("written")
      .then(wtick(C)).then(wclose).then(wtick(WAIT)).then(connect("r1", "h1", 0)).then(readListAs("r1", "public"))
      .then(wpublish).then(deliver("r1")).then(judgeMsg("r1", 0))
      .expect(not(WrittenSecrecy))
}

// Two name rules of INFRA-7180's draft v15 (dispatch://INFRA-7053/comment/6083b79c-bef5-4c26-a6de-23a654188c35), with
// INFRA-8632's order for rule 1 (dispatch://INFRA-7053/comment/5d266915-ede2-4ef1-ba5d-b9e81022f634). Session a was
// replaced by b, the holder of a's direct name Da; c replaces b.
// Rule 1: at a move back of a the read service first takes Da out of b's list and notes in b's record that it went
// back, then writes the end by the move; the tool hears `ended` only when both stand. Rule 2: while a list that counts
// names a holder, the holder's own list gives no names; the place in the log decides only between two lists that still
// name one session.
module wayANames {
  import waFault.*

  pure val ENDLIFE = 72  // hours: the end by a move leaves the log with its age.
  // ---- Rule 1 ----
  // `blist`, `clist`: the names that b's and c's lists give; `back`: b's record's note of names that went back;
  // `endAt`: when the end by the move was written (-1: none); `tool`: "awake" (a on the new path), "asking", "serving"
  // (the tool heard `ended`, and the old side serves a). `deliveries`: for each message to a, the paths that deliver it.
  type R1 = {
    now: int, blist: Set[str], clist: Set[str], cOn: bool, back: Set[str], endAt: int, tool: str,
    deliveries: List[Set[str]],
  }
  var r1s: R1
  def endStands: bool = r1s.endAt >= 0 and r1s.now < r1s.endAt + ENDLIFE
  def removed: bool = not(r1s.blist.contains("Da"))
  // Who gets a message to a on the new path: a while it is awake there; nobody while its end stands; after that the
  // holder whose list gives Da (c's once c has replaced b).
  def newPath: Set[str] =
    if (r1s.tool == "awake" or (r1s.tool == "asking" and r1s.endAt < 0)) Set("a")
    else if (endStands) Set()
    else if (r1s.cOn) (if (r1s.clist.contains("Da")) Set("c") else Set())
    else if (r1s.blist.contains("Da")) Set("b") else Set()
  def oldPath: Set[str] = if (r1s.tool == "serving") Set("a") else Set()

  action r1init: bool = r1s' = {
    now: 0, blist: Set("Db", "Da"), clist: Set(), cOn: false, back: Set(), endAt: -1, tool: "awake", deliveries: [],
  }
  action moveBack: bool = all { r1s.tool == "awake", r1s' = { ...r1s, tool: "asking" } }
  // The read service's two writes. Fault "no-note" leaves the note out of b's record.
  action takeName: bool = all {
    r1s.tool == "asking", not(removed),
    r1s' = { ...r1s, blist: r1s.blist.exclude(Set("Da")), back: if (FAULT == "no-note") r1s.back else r1s.back.union(Set("Da")) },
  }
  action writeEnd: bool = all { r1s.tool == "asking", r1s.endAt < 0, r1s' = { ...r1s, endAt: r1s.now } }
  // The tool asks again; the read service goes on with what is missing, in its order, and answers `ended` when both
  // stand. Fault "end-first" writes the end first and, asked again, answers `ended` once the end stands.
  action askAgain: bool = all {
    r1s.tool == "asking",
    if (FAULT == "end-first")
      if (r1s.endAt < 0) r1s' = { ...r1s, endAt: r1s.now } else r1s' = { ...r1s, tool: "serving" }
    else if (not(removed)) r1s' = { ...r1s, blist: r1s.blist.exclude(Set("Da")), back: r1s.back.union(Set("Da")) }
    else if (r1s.endAt < 0) r1s' = { ...r1s, endAt: r1s.now }
    else r1s' = { ...r1s, tool: "serving" },
  }
  // c replaces b and takes over b's names, less those that b's record notes as gone back.
  action replaceHolder: bool = all {
    not(r1s.cOn),
    r1s' = { ...r1s, cOn: true, clist: r1s.blist.union(Set("Da")).exclude(r1s.back).union(Set("Dc")) },
  }
  action hours(h: int): bool = all { h > 0, r1s' = { ...r1s, now: r1s.now + h } }
  action mailToA: bool = r1s' = { ...r1s, deliveries: r1s.deliveries.append(newPath.union(oldPath)) }
  // A message to a is delivered by one path, never by both (the draft: "so the two never deliver at once").
  val OnePath: bool = r1s.deliveries.indices().forall(i => not(r1s.deliveries[i].contains("a") and r1s.deliveries[i].size() > 1))
  val DeliveredR1: bool = r1s.deliveries.indices().forall(i => r1s.deliveries[i] != Set())

  // ---- Rule 2 ----
  // The log's lists in order: (session, names it gives); `crashed`: b crashed with its own list in flight; `cReadUpTo`:
  // the place up to which c read b's old mailbox; `copies`: for each message to a, its place and the mailbox it went to.
  type R2 = { lists: List[(str, Set[str])], inFlight: bool, cReadUpTo: int, copies: List[(int, str)] }
  var r2s: R2
  // A session's list is named by a list that counts: the newest list of another session gives its direct name.
  pure val NAMEOF = Map("a" -> "Da", "b" -> "Db", "c" -> "Dc")
  def newestOf(x: str, q: int): int =
    0.to(q - 1).filter(p => p < r2s.lists.length() and r2s.lists[p]._1 == x).fold(-1, (a, p) => if (p > a) p else a)
  def namedByCounting(x: str, q: int): bool =
    0.to(q - 1).exists(p => p < r2s.lists.length() and r2s.lists[p]._1 != x and newestOf(r2s.lists[p]._1, q) == p
      and r2s.lists[p]._2.contains(NAMEOF.get(x)))
  // The owner of Da for a message at place q. Fault "late-list-names": the place alone decides.
  def ownerAt(q: int): str =
    val cands = 0.to(q - 1).filter(p => p < r2s.lists.length() and r2s.lists[p]._2.contains("Da") and
      (FAULT == "late-list-names" or not(namedByCounting(r2s.lists[p]._1, q))))
    if (cands == Set()) "a" else r2s.lists[cands.fold(-1, (a, p) => if (p > a) p else a)]._1
  action r2init: bool = r2s' = { lists: [("b", Set("Db", "Da"))], inFlight: true, cReadUpTo: 0, copies: [] }
  // b crashes with its own list in flight; c replaces it, takes its names and reads b's old mailbox up to its list.
  action cReplacesB: bool = all {
    r2s' = { ...r2s, lists: r2s.lists.append(("c", Set("Dc", "Db", "Da"))), cReadUpTo: r2s.lists.length() + 1 },
  }
  action lateList: bool = all { r2s.inFlight, r2s' = { ...r2s, lists: r2s.lists.append(("b", Set("Db", "Da"))), inFlight: false } }
  action mailToA2: bool =
    val q = r2s.lists.length() + r2s.copies.length()
    r2s' = { ...r2s, copies: r2s.copies.append((q, ownerAt(r2s.lists.length()))) }
  // Each message to a lands in a mailbox that somebody reads: c's own, or b's below the place up to which c read it.
  val InheritedMailRead: bool = r2s.copies.indices().forall(i =>
    r2s.copies[i]._2 == "c" or (r2s.copies[i]._2 == "b" and r2s.copies[i]._1 < r2s.cReadUpTo))
}

module wayANamesRuns {
  import wayANames.*
  action keep2: bool = r2s' = r2s
  action keep1: bool = r1s' = r1s

  // Rule 1 with a stop between the two writes: the read service takes Da out of b's list and stops; the tool asks
  // again, the end is written, and `ended` comes. b is replaced right after; c takes b's names but not Da. Once the end
  // has left the log, a message to a goes by the old path alone, and c does not get Da.
  action moveBackStop: bool =
    all { r1init, r2init }.then(all { moveBack, keep2 }).then(all { takeName, keep2 })
      .then(all { askAgain, keep2 }).then(all { askAgain, keep2 })
      .then(all { replaceHolder, keep2 }).then(all { hours(ENDLIFE), keep2 }).then(all { mailToA, keep2 })
  run moveBackCaseTest = moveBackStop.expect(OnePath and DeliveredR1 and not(r1s.clist.contains("Da")))
  // Fault "no-note": c takes Da back with b's other names, and after 72 hours both paths deliver.
  run noNoteTest = moveBackStop.expect(not(OnePath) and r1s.clist.contains("Da"))
  // Fault "end-first": the end is written, the read service stops, the tool asks again and hears `ended` with Da still
  // in b's list; after 72 hours both paths deliver.
  run endFirstTest =
    all { r1init, r2init }.then(all { moveBack, keep2 }).then(all { askAgain, keep2 }).then(all { askAgain, keep2 })
      .then(all { hours(ENDLIFE), keep2 }).then(all { mailToA, keep2 })
      .expect(not(OnePath))

  // Rule 2: b crashes with its own list in flight; c replaces b and takes its names; b's late list lands above c's. A
  // message to a goes to c, which reads its own mailbox.
  action lateHolderList: bool =
    all { r1init, r2init }.then(all { cReplacesB, keep1 }).then(all { lateList, keep1 }).then(all { mailToA2, keep1 })
  run lateListCaseTest = lateHolderList.expect(InheritedMailRead and r2s.copies[0]._2 == "c")
  // Fault "late-list-names": the late list's place decides; the message goes to b's mailbox above the place up to which
  // c read it, which nobody reads.
  run lateListNamesTest = lateHolderList.expect(not(InheritedMailRead))
}

// Item 14: a session goes back to the listener and moves onto the new path again. Rules: INFRA-7180's draft v15,
// points 12, 13 and 15 (local copy /legion/scratch/tmp/sm-now.md, "A move, either way"); INFRA-8632's stored list
// (`from` after a move, `ended: move`, `came_with`); 42f83ce3 and 9dc2e026 (each copy carries the number of the list
// that made it; after a move onto the new path a copy made by a list older than the one the session came with does
// not count, for fan-out, the read service and the library). One session and one slice. The old side is the
// listener's consumer: it delivers the log in order from its place, each delivery confirmed at once. The new side is
// fan-out's copies in the session's mailbox and the read service. The host shows each message once (its record of
// ids), and must show them in the log's order. A former owner appears only as copies that it made without writing the
// slice's place, and as one late copy.
// The start place at a move, as INFRA-8632 settled it (dispatch://INFRA-8632/comment/60f02bf0-bf57-4113-9a42-2a8bcf2c1062,
// fe8cdaa1, b53bee06, 0d28aee9, 8be533dc, 34f9876e, 9261311b, 48d91462):
// - The read service decides, and the list says it: (1) the last entry on the list subject names the move: a later
//   list, which keeps `from` (the start place with the log's identity); (2) the record names the move with the word
//   "the first list does not stand yet": still the first, the place not set again; (3) the record names it without
//   the word, or the newest copy names it, or the library's saved word (`path_change_saved`) names it while the log
//   has the identity that the word names: away long, no `from`, a gap; (4) else the first: the place, the move and the
//   word in one record write, then the list with `from`. The first record write after the list stands takes the word
//   out. The old side's topics go into a list only until the host has saved a word of this move.
// - Fan-out follows `from`: the behind mark at the start place, then the row's note "start place of move N taken",
//   then the first copy. It takes the start place unless the row's note names the move, and passes over what the
//   newest copy of the move covers. Under another log identity it begins at `from`'s number or at the restored log's
//   end, whichever is lower. It reads the record of moves only for its answer to the tool after a move back.
// Topics A and B; time in hours; a message, an end and a list that is not written again end after 72 hours. Left
// out: the mailboxes' identity (no loss of the mailboxes here, and 087aed3c dropped it from the word); a word of an
// earlier move (b224a985); copies ending by age; a loss of the session records alone; renewals as entries of their
// own (a present session's list is written again in place).
module wayAMoves {
  import waFault.*

  pure val AGE = 72
  // A log entry: a message of topic `tp`, a list of the session, or the end of a list by a move. A list or an end
  // names `cw`, the move by which the session came (`came_by`); a list has its topics and `from`, the start place (-1:
  // none, the list's own place), with `flid`, the log's identity beside it. `gone`: a newer entry of the session
  // replaced it on the list subject. `el`: the log's identity when it was written, which a restore keeps; `t`: the
  // hour it was stored; `lt` (a message): the hour of the session's newest list before it (-1: none in this stay).
  // The ghost `gb` (a message): it came before the first list of the stay that owes it was written.
  type VEnt = {
    kind: str, cw: int, tp: str, tps: Set[str], from: int, flid: int, gone: bool, el: int, t: int, lt: int, gb: bool,
  }
  // A copy: its message's number in the log, the message's identity, and the move that the list which made it names
  // (the header `Envoy-Change`).
  type VCopy = { m: int, id: int, cw: int }
  // A list as fan-out keeps it in the row and the mark: its number in the log, its move and its topics.
  type VList = { num: int, cw: int, tps: Set[str] }
  // Fan-out's row for the session: its place; whether it is behind (its mark stands at `pos`); the list by which it
  // copies; `from`, no copy at or below it; the end's place (-1: none); `stay`, the move of the list by which it wrote
  // that place or mark; `note`, the move whose start place it has taken (0: none).
  type VFan = { pos: int, behind: bool, lst: VList, from: int, endAt: int, stay: int, note: int }
  // The tool's move back: its step, the reads still to make in their order, what they gave, and the place it stored.
  type VTool = { step: str, todo: List[str], f: int, n: int, rp: int, fin: int, start: int }
  // A move's start place: the move, a number in the log and the log's identity then.
  type VPlace = { mv: int, num: int, lid: int }
  // A gap told to the session: the numbers above `lo` up to `hi`, under log identity `lid`, and why.
  type VGap = { lid: int, lo: int, hi: int, why: str }
  // The session's record in the read service: copies finished, the number in the log of the last message finished,
  // the move that it names (`came_with`), the word "the first list does not stand yet", the start place, and the gaps
  // noted that the next write after the list takes out.
  type VRec = { place: int, fin: int, cw: int, open: bool, sp: int, slid: int, gap: Set[VGap] }
  type V = {
    log: int -> VEnt, last: int,
    lfirst: int,  // the log's first number: every message below it has ended by age
    lid: int,     // the log's identity
    rend: int,    // the log's last number when it was last restored
    now: int,
    slice: int,   // the slice's place in the log
    fan: VFan,
    // Fan-out's owner: whether one runs, and the steps of a start place still to do, for list `tk` from `start`.
    own: { on: bool, todo: List[str], tk: VList, start: int },
    mbox: List[VCopy],
    rec: VRec,
    // The read service's list in hand, between its decision and the list's write.
    rq: { on: bool, from: int, flid: int, tps: Set[str], away: bool },
    path: str,      // the sign-in's stored path
    newConn: bool,  // a connection of the session on the new path is alive
    cons: { on: bool, pos: int },  // the listener's consumer and the place up to which it delivered
    tool: VTool,
    late: List[VCopy],  // a paused former owner's copy in flight
    shown: List[int],   // what the host showed as new, in order (message identities)
    movedAt: int,       // the mailbox's number of copies at the last move onto the new path
    mv: int,            // the session's newest move onto the new path
    pc: VPlace,         // that move's start as the library has it (`path_change`)
    mvAt: VPlace,       // the record of moves
    present: bool,      // the agent runs (its list is written again)
    want: Set[str],     // the host's topics
    oldTps: Set[str],   // the old side's topics at the move
    req: { on: bool, tps: Set[str] },                     // the library's list, until it is answered
    ans: { on: bool, mv: int, lid: int, tps: Set[str] },  // the answer `stored`, with its word and added topics
    saved: { mv: int, lid: int },                         // the word that the host saved (move 0: none)
    told: Set[VGap],
    bk: { on: bool, log: int -> VEnt, last: int, rec: VRec, mvAt: VPlace },  // a backup of the log and the records
    // Ghosts: the moves whose start place fan-out took since its bucket last came back empty; whether the last take
    // was a second one; a copy of mail from before its topic's follow made after a second take; a list that brought
    // back a topic that the host had ended; a list of the present stay has been written.
    gtook: Set[int], gre: bool, gearly: bool, gtopic: bool, gfl: bool,
  }
  var v: V

  pure val NOTOOL = { step: "none", todo: [], f: 0, n: 0, rp: 0, fin: 0, start: 0 }
  pure val NOLIST: VList = { num: 0, cw: 0, tps: Set() }
  pure val NOREC: VRec = { place: 0, fin: 0, cw: 0, open: false, sp: 0, slid: 0, gap: Set() }
  pure val NORQ = { on: false, from: -1, flid: 0, tps: Set(), away: false }
  pure val NOPLACE: VPlace = { mv: 0, num: 0, lid: 1 }
  pure val NOOWN = { on: false, todo: [], tk: NOLIST, start: 0 }
  pure def vmin(a: int, b: int): int = if (a < b) a else b
  pure def vmax(a: int, b: int): int = if (a > b) a else b
  pure def firstOf(s: Set[int]): int = s.fold(0, (a, p) => if (a == 0 or p < a) p else a)
  pure def newestOf(s: Set[int]): int = s.fold(0, (a, p) => if (p > a) p else a)
  // Fault "note-first" writes the row's note before the mark.
  pure val ORDER: List[str] = if (FAULT == "note-first") ["note", "mark"] else ["mark", "note"]

  // On the old path, never moved, with the host's topics `w`.
  action vinitWith(w: Set[str]): bool = v' = {
    log: Map(), last: 0, lfirst: 1, lid: 1, rend: 0, now: 0, slice: 0,
    fan: { pos: 0, behind: false, lst: NOLIST, from: 0, endAt: -1, stay: 0, note: 0 },
    own: { ...NOOWN, on: true }, mbox: [], rec: NOREC, rq: NORQ, path: "old", newConn: false,
    cons: { on: true, pos: 0 }, tool: NOTOOL, late: [], shown: [], movedAt: 0, mv: 0, pc: NOPLACE, mvAt: NOPLACE,
    present: true, want: w, oldTps: Set(), req: { on: false, tps: Set() }, ans: { on: false, mv: 0, lid: 0, tps: Set() },
    saved: { mv: 0, lid: 0 }, told: Set(), bk: { on: false, log: Map(), last: 0, rec: NOREC, mvAt: NOPLACE },
    gtook: Set(), gre: false, gearly: false, gtopic: false, gfl: false,
  }
  action vinit: bool = vinitWith(Set("A"))

  def ent(q: int): VEnt = v.log.get(q)
  // A message's identity: its number under the log's first identity, and apart from those under a later one.
  def idOf(q: int): int = (ent(q).el - 1) * 1000 + q
  def vlistOf(q: int): VList = { num: q, cw: ent(q).cw, tps: ent(q).tps }
  // A surviving behind mark keeps the list that counted there until the pass reaches a newer list's own place.
  // Fault "takeover-by-newest-list" replaces it with the newest list before that place is reached.
  def listForStart(l: VList): VList =
    if (FAULT != "takeover-by-newest-list" and v.fan.behind and v.fan.stay == l.cw and v.fan.lst.num <= l.num)
      v.fan.lst
    else l
  // An entry of the list subject that the log still holds: not replaced, and not ended by age.
  def onSubject(q: int): bool =
    (ent(q).kind == "list" or ent(q).kind == "end") and not(ent(q).gone) and v.now < ent(q).t + AGE
  def lastOnSubject: int = 1.to(v.last).fold(0, (a, q) => if (onSubject(q)) q else a)
  def newestList: int =
    val p = lastOnSubject
    if (p > 0 and ent(p).kind == "list") p else 0
  // The lists of the present stay, replaced or not.
  def stayLists: Set[int] = 1.to(v.last).filter(p => ent(p).kind == "list" and ent(p).cw == v.mv)
  // A new entry of the session on the list subject replaces the ones before it.
  def replaced(lg: int -> VEnt): int -> VEnt =
    lg.keys().mapBy(q => if (lg.get(q).kind == "list" or lg.get(q).kind == "end") { ...lg.get(q), gone: true } else lg.get(q))
  // A present agent writes its list again: the one that stands is as young as hour t.
  def renewed(lg: int -> VEnt, t: int): int -> VEnt =
    lg.keys().mapBy(q =>
      if (lg.get(q).kind == "list" and not(lg.get(q).gone) and v.now < lg.get(q).t + AGE) { ...lg.get(q), t: t }
      else lg.get(q))

  // A copy counts as made only if its list is the one the session came with or a later one: each copy names the
  // change, and the row takes the change from the copy it confirms (draft v101 point 2). Fault "came-with-ignored"
  // counts every copy, everywhere; fault "library-takes-late" only in the read service and the library, while fan-out
  // keeps the rule; fault "row-of-earlier-stay" (RS1) only in fan-out's skip, as a row that does not name the change
  // by which the session came; fault "row-present-change" (RS3) in fan-out's skip for a copy that lands after the
  // move, as a row that takes the session's present change instead of the copy's.
  def countedFan(c: VCopy): bool = FAULT == "came-with-ignored" or FAULT == "row-of-earlier-stay" or c.cw >= v.fan.lst.cw
  def countedLib(c: VCopy): bool = FAULT == "came-with-ignored" or FAULT == "library-takes-late" or c.cw >= v.rec.cw
  // Point 3's skip: a message at or below the session's newest copy that counts is there already. A copy counts for
  // it only while the log holds the same message at its number.
  def sameEntry(c: VCopy): bool = c.m <= v.last and ent(c.m).kind == "msg" and idOf(c.m) == c.id
  def newestCounted(mb: List[VCopy]): int = mb.indices().fold(0, (a, i) =>
    if ((countedFan(mb[i]) or (FAULT == "row-present-change" and i >= v.movedAt)) and sameEntry(mb[i]) and mb[i].m > a)
      mb[i].m
    else a)
  // The list by which fan-out copies covers message q: its topic, and the list stood when q came. A list counts from
  // its start place up to its own place, and after it while it is written again within 72 hours.
  def covered(q: int): bool =
    v.fan.lst.num > 0 and v.fan.lst.tps.contains(ent(q).tp) and
    (q < v.fan.lst.num or (ent(q).lt >= 0 and ent(q).t < ent(q).lt + AGE))
  // Fan-out handles entry q for the session: a message gets a copy, by the list in force, unless the log no longer
  // holds it, it lies at or below `from`, is there already, or lies at or after the end's place. Fault
  // "copies-past-end" goes on copying after the end (as for a session's own end).
  def copyFor(q: int): List[VCopy] =
    if (ent(q).kind == "msg" and q >= v.lfirst and q > v.fan.from and covered(q) and q > newestCounted(v.mbox) and
        (v.fan.endAt < 0 or q < v.fan.endAt or FAULT == "copies-past-end"))
      v.mbox.append({ m: q, id: idOf(q), cw: v.fan.lst.cw })
    else v.mbox
  // A copy of a message from before its topic's follow: the first list of the stay that names the topic is not the
  // stay's first list, and lies above the message.
  def early(q: int): bool =
    val named = stayLists.filter(p => ent(p).tps.contains(ent(q).tp))
    named != Set() and firstOf(named) != firstOf(stayLists) and q < firstOf(named)
  def withCopy(q: int): V =
    val mb = copyFor(q)
    { ...v, mbox: mb, gearly: v.gearly or (mb.length() > v.mbox.length() and v.gre and early(q)) }
  def show(id: int): List[int] = if (v.shown.indices().exists(i => v.shown[i] == id)) v.shown else v.shown.append(id)
  // A message that has ended by age before fan-out read it: the session gets a gap entry, if a list is in force.
  def ageGap(q: int): Set[VGap] = if (v.fan.lst.num > 0) Set({ lid: v.lid, lo: q - 1, hi: q, why: "age" }) else Set()

  // ---- Fan-out ----
  // The row's note names the move: the start place was taken. Fault "row-lacks-note" has no note; fault
  // "newest-copy-decides" also takes the newest copy's move for the note.
  def taken(l: VEnt): bool =
    FAULT != "row-lacks-note" and
    (v.fan.note == l.cw or (FAULT == "newest-copy-decides" and v.mbox != [] and v.mbox[v.mbox.length() - 1].cw == l.cw))
  // The start place that list q makes fan-out take (-1: none). Under another log identity than `from` names, the lower
  // of `from`'s number and the restored log's end (fault "from-number-raw" takes the number). Fault
  // "start-from-record" takes the start from the record of moves instead of the list.
  def startOf(q: int): int =
    val l = ent(q)
    val byRecord = FAULT == "start-from-record"
    val f = if (not(byRecord)) l.from else if (v.mvAt.mv == l.cw) v.mvAt.num else -1
    val fl = if (byRecord) v.mvAt.lid else l.flid
    if (f < 0 or taken(l)) -1 else if (fl == v.lid or FAULT == "from-number-raw") f else vmin(f, v.rend)
  // Fan-out meets list q with no start place to take: it copies by that list from here; a list of another stay
  // begins at its own place.
  def meet(q: int): VFan =
    if (ent(q).cw == v.fan.stay) { ...v.fan, lst: vlistOf(q), pos: q }
    else { ...v.fan, lst: vlistOf(q), pos: q, stay: ent(q).cw, from: q, endAt: -1 }

  action vpublishOn(tp: str): bool =
    val n = v.last + 1
    val sl = newestOf(stayLists)
    val lt = if (sl == 0) -1 else if (v.present) v.now else ent(sl).t
    v' = { ...v, last: n,
      log: v.log.put(n, { kind: "msg", cw: 0, tp: tp, tps: Set(), from: -1, flid: 0, gone: false, el: v.lid, t: v.now,
        lt: lt, gb: not(v.gfl) }) }
  action vpublish: bool = vpublishOn("A")
  // The live path: the slice passes the next entry. A list whose start place fan-out is to take holds it until the
  // steps of the start place are done; another list becomes the one by which it copies, unless the session is behind;
  // a session that is not behind gets its copy, or a gap entry for a message that has ended by age. When the slice
  // passes the end by a move, a standing mark ends (reason "moved"). The row names a list before the place passes it
  // (one step here); fault "place-before-list-row" passes it first and writes the row in a step of its own after.
  action vsliceStep: bool = all {
    v.own.on, v.own.todo == [], v.slice < v.last,
    val q = v.slice + 1
    val isList = ent(q).kind == "list" and onSubject(q)
    val st = if (isList) startOf(q) else -1
    val markEnds = v.fan.behind and v.fan.endAt >= 0 and q >= v.fan.endAt
    v' =
      if (st >= 0) { ...v, slice: q, own: { ...v.own, todo: ORDER, tk: vlistOf(q), start: st } }
      else if (isList and FAULT == "place-before-list-row" and not(v.fan.behind))
        { ...v, slice: q, own: { ...v.own, todo: ["row"], tk: vlistOf(q), start: q } }
      else if (isList) { ...v, slice: q, fan: if (v.fan.behind) v.fan else meet(q) }
      else if (v.fan.behind and not(markEnds)) { ...v, slice: q }
      else if (ent(q).kind == "msg" and q < v.lfirst)
        { ...v, slice: q, fan: { ...v.fan, behind: false, pos: vmax(q, v.fan.pos) }, told: v.told.union(ageGap(q)) }
      else
        { ...withCopy(q), slice: q,
          fan: { ...v.fan, behind: false, pos: if (not(v.fan.behind) and q > v.fan.pos) q else v.fan.pos } },
  }
  // The steps of a start place, in their order: the behind mark at the start place, which carries the list (fault
  // "mark-of-earlier-stay", RS2, keeps a standing mark instead), and the row's note. Under "place-before-list-row" the
  // row's write of a list that the place has passed is such a step too.
  action vfollowStep: bool = all {
    v.own.on, v.own.todo != [],
    val tk = v.own.tk
    val keep = FAULT == "mark-of-earlier-stay" and v.fan.behind
    val rest = { ...v.own, todo: v.own.todo.tail() }
    v' =
      if (v.own.todo.head() == "row") { ...v, own: rest, fan: meet(v.own.start) }
      else if (v.own.todo.head() == "mark")
        { ...v, own: rest, gtook: v.gtook.union(Set(tk.cw)), gre: v.gtook.contains(tk.cw),
          fan: { ...v.fan, pos: if (keep) v.fan.pos else v.own.start, behind: keep or v.own.start < v.slice,
            lst: listForStart(tk),
            from: if (keep) v.fan.from else v.own.start, stay: tk.cw, endAt: -1 } }
      else { ...v, own: rest, fan: { ...v.fan, note: tk.cw } },
  }
  // The read-back uses the mark's list below a newer list's own place, then the newer list from there, even if its
  // list-subject entry has since been replaced. A message that has ended by age gets a gap entry.
  action vbackStep: bool = all {
    v.own.on, v.own.todo == [], v.fan.behind, v.fan.pos < v.slice,
    val q = v.fan.pos + 1
    val nf = { ...v.fan, pos: q, behind: q < v.slice }
    v' =
      if (ent(q).kind == "list" and q >= v.fan.lst.num) { ...v, fan: { ...meet(q), behind: q < v.slice } }
      else if (ent(q).kind == "msg" and q < v.lfirst) { ...v, fan: nf, told: v.told.union(ageGap(q)) }
      else { ...withCopy(q), fan: nf },
  }
  // The owner marks the session as suspended: it is behind from its place.
  action vsuspend: bool = all { v.path == "new", not(v.fan.behind), v' = { ...v, fan: { ...v.fan, behind: true } } }
  // A former owner copies entry q and stops before it writes the slice's place; or keeps the copy in flight.
  action vownerCopies(q: int): bool = all { q <= v.last, v' = { ...v, mbox: copyFor(q) } }
  action vlateMake(q: int): bool = all { q <= v.last, v' = { ...v, late: [{ m: q, id: idOf(q), cw: v.fan.lst.cw }] } }
  // The late copy lands as the mailbox's next copy: its condition (the newest copy) still holds.
  action vlateLand: bool = all { v.late != [], v' = { ...v, mbox: v.mbox.concat(v.late), late: [] } }
  // Fan-out's owner stops: what it held in memory goes; the row, the mark and the slice's place stay.
  action vstop: bool = all { v.own.on, v' = { ...v, own: NOOWN } }
  // A new owner reads the session's row and its newest list (the last entry on its list subject), and takes the start
  // place as the list says. Else, with the row lost, the one look of draft v118 at the slice's place n: a list
  // written above n counts from its own place, with a gap entry up to the number before it.
  action vtakeover: bool = all {
    not(v.own.on),
    val p = newestList
    val st = if (p > 0) startOf(p) else -1
    val n = v.slice
    val lost = v.fan.lst.num == 0
    val gap = if (lost and p > n + 1) Set({ lid: v.lid, lo: n, hi: p - 1, why: "bucket" }) else Set()
    v' =
      if (st >= 0) { ...v, own: { on: true, todo: ORDER, tk: vlistOf(p), start: st }, told: v.told.union(gap) }
      else if (lost and p > 0)
        { ...v, own: { ...NOOWN, on: true }, told: v.told.union(gap),
          fan: { ...v.fan, lst: vlistOf(p), stay: ent(p).cw, pos: n, from: vmax(n, p), endAt: -1 } }
      else { ...v, own: { ...NOOWN, on: true } },
  }
  // Fan-out's bucket comes back empty: the rows, the marks, the slice's place and the owner are gone; the slice starts
  // again just below the log's first number (draft v140).
  action vbucketLost: bool = v' = { ...v, slice: v.lfirst - 1,
    fan: { pos: v.lfirst - 1, behind: false, lst: NOLIST, from: v.lfirst - 1, endAt: -1, stay: 0, note: 0 },
    own: NOOWN, gtook: Set() }

  // ---- The read service and the library ----
  def newestCopyCw: int = if (v.mbox == []) 0 else v.mbox[v.mbox.length() - 1].cw
  // Fault "word-any-identity" lets the saved word count whatever the log's identity.
  def wordCounts: bool = v.saved.mv == v.mv and (v.saved.lid == v.lid or FAULT == "word-any-identity")
  // The rule, lines (1) to (4). Fault "no-line-two" leaves line (2) out.
  def vrule: int =
    val ls = lastOnSubject
    if (ls > 0 and ent(ls).cw == v.mv) 1
    else if (v.rec.cw == v.mv and v.rec.open and FAULT != "no-line-two") 2
    else if (v.rec.cw == v.mv or newestCopyCw == v.mv or wordCounts) 3
    else 4
  // What was owed from start place f and lies below the log's first number has ended unread: a gap.
  def gapBelow(f: int, fl: int): Set[VGap] =
    val s = if (fl == v.lid) f else vmin(f, v.rend)
    if (s < v.lfirst - 1) Set({ lid: v.lid, lo: s, hi: v.lfirst - 1, why: "first" }) else Set()
  // Fault "old-topics-always" adds them whatever the word.
  def listTps: Set[str] =
    if (v.saved.mv == v.mv and FAULT != "old-topics-always") v.req.tps else v.req.tps.union(v.oldTps)
  // The read service decides on the library's list. Line (2) notes a gap that it finds in a record write of its own,
  // which keeps the word (fault "word-next-write" takes the word out there); fault "later-list-no-from" leaves `from`
  // out of a later list.
  action vrsDecide: bool = all {
    v.req.on, not(v.rq.on), v.path == "new",
    val r = vrule
    val ls = lastOnSubject
    val g2 = gapBelow(v.rec.sp, v.rec.slid)
    val d =
      if (r == 1)
        { ...v, rq: { on: true, from: if (FAULT == "later-list-no-from") -1 else ent(ls).from, flid: ent(ls).flid,
          tps: listTps, away: false } }
      else if (r == 2)
        { ...v, rq: { on: true, from: v.rec.sp, flid: v.rec.slid, tps: listTps, away: false },
          rec: if (g2.subseteq(v.rec.gap)) v.rec else { ...v.rec, gap: v.rec.gap.union(g2), open: FAULT != "word-next-write" } }
      else if (r == 3) { ...v, rq: { on: true, from: -1, flid: 0, tps: listTps, away: true } }
      else
        { ...v, rq: { on: true, from: v.pc.num, flid: v.pc.lid, tps: listTps, away: false },
          rec: { place: v.mbox.length(), fin: v.pc.num, cw: v.mv, open: true, sp: v.pc.num, slid: v.pc.lid,
            gap: gapBelow(v.pc.num, v.pc.lid) } }
    v' = { ...d, gtopic: v.gtopic or (v.saved.mv == v.mv and not(listTps.subseteq(v.req.tps))) },
  }
  // Then the list: it replaces the session's entry before it on the list subject, and its answer `stored` carries the
  // word and the topics added; the gaps noted in the record, and the gap of a session away long, are told with it.
  action vrsList: bool = all {
    v.rq.on,
    val n = v.last + 1
    val l = { kind: "list", cw: v.mv, tp: "", tps: v.rq.tps, from: v.rq.from, flid: v.rq.flid, gone: false, el: v.lid,
      t: v.now, lt: -1, gb: false }
    v' = { ...v, log: replaced(v.log).put(n, l), last: n, rq: NORQ, req: { ...v.req, on: false },
      ans: { on: true, mv: v.mv, lid: v.lid, tps: v.rq.tps.exclude(v.req.tps) },
      told: v.told.union(v.rec.gap).union(if (v.rq.away) Set({ lid: v.lid, lo: 0, hi: n, why: "away" }) else Set()),
      gfl: true },
  }
  // The read service stops between its record write and its list write; the library asks again.
  action vrsStop: bool = all { v.rq.on, v' = { ...v, rq: NORQ } }
  // The first record write after the list stands takes the word out.
  action vrsClose: bool = all {
    v.rec.cw == v.mv, v.rec.open, lastOnSubject > 0, ent(lastOnSubject).kind == "list", ent(lastOnSubject).cw == v.mv,
    v' = { ...v, rec: { ...v.rec, open: false, gap: Set() } },
  }
  // The host saves the answer: the word, and the topics added.
  action vsave: bool = all {
    v.ans.on,
    v' = { ...v, saved: { mv: v.ans.mv, lid: v.ans.lid }, want: v.want.union(v.ans.tps), ans: { ...v.ans, on: false } },
  }
  // The library states its list anew: a topic followed or ended, or a renewal.
  action vstate(t: Set[str]): bool = all {
    v.present, v.path == "new", not(v.req.on), v' = { ...v, want: t, req: { on: true, tps: t } },
  }
  action vleave: bool = all { v.present, v' = { ...v, present: false, log: renewed(v.log, v.now) } }
  action vreturn: bool = all {
    not(v.present), v' = { ...v, present: true, req: if (v.path == "new") { on: true, tps: v.want } else v.req },
  }
  // h hours pass: a present agent's list is written again; messages 72 hours old end.
  action vhours(h: int): bool = all {
    h > 0,
    val t = v.now + h
    val lg = if (v.present) renewed(v.log, t) else v.log
    val aged = 1.to(v.last).filter(q => lg.get(q).kind == "msg" and lg.get(q).t + AGE <= t)
    v' = { ...v, now: t, log: lg, lfirst: vmax(v.lfirst, newestOf(aged) + 1) },
  }
  // A backup of the log and the session records (the read service's and the record of moves).
  action vbackup: bool = all {
    not(v.bk.on), v' = { ...v, bk: { on: true, log: v.log, last: v.last, rec: v.rec, mvAt: v.mvAt } },
  }
  // The log and the session records come back from the backup, the log under a new identity; the mailboxes and fan-out's
  // bucket stay. A place above the restored log's end comes down to it, as for a slice under another identity.
  action vrestore: bool = all {
    v.bk.on,
    val e = v.bk.last
    v' = { ...v, log: v.bk.log, last: e, lid: v.lid + 1, rend: e, rec: v.bk.rec, mvAt: v.bk.mvAt, rq: NORQ,
      lfirst: vmin(v.lfirst, e + 1), slice: vmin(v.slice, e), cons: { ...v.cons, pos: vmin(v.cons.pos, e) },
      fan: { ...v.fan, pos: vmin(v.fan.pos, e), from: vmin(v.fan.from, e), endAt: if (v.fan.endAt > e) -1 else v.fan.endAt },
      bk: { ...v.bk, on: false } },
  }

  // ---- The session, the old side and the tool ----
  // The session on the new path finishes its next copy, once the read service has set its place for this move; the
  // read service passes over one that does not count.
  action vread: bool = all {
    v.newConn, v.present, v.rec.cw == v.mv, v.rec.place < v.mbox.length(),
    val c = v.mbox[v.rec.place]
    v' = { ...v, shown: if (countedLib(c)) show(c.id) else v.shown,
      rec: { ...v.rec, place: v.rec.place + 1, fin: if (countedLib(c)) c.m else v.rec.fin } },
  }
  // The listener delivers the next entry, once the old side serves and the last new connection has ended.
  action vdeliverOld: bool = all {
    v.path == "old", v.cons.on, not(v.newConn), v.cons.pos < v.last,
    val q = v.cons.pos + 1
    v' = { ...v, cons: { ...v.cons, pos: q }, shown: if (ent(q).kind == "msg" and q >= v.lfirst) show(idOf(q)) else v.shown },
  }
  // The listener delivers the rest of the log.
  action vdrainOld: bool = all {
    v.path == "old", v.cons.on, not(v.newConn),
    v' = { ...v, cons: { ...v.cons, pos: v.last },
      shown: range(v.cons.pos + 1, v.last + 1).foldl(v.shown, (l, q) =>
        if (ent(q).kind == "msg" and q >= v.lfirst and not(l.indices().exists(i => l[i] == idOf(q)))) l.append(idOf(q))
        else l) },
  }
  // Point 12, after the last old connection has ended: the place that the old side has had confirmed is the move's
  // start, in the record of moves and in the library's `path_change`; the old consumer goes; a running agent states
  // its list, with the old side's topics.
  action vmove: bool = all {
    v.path == "old", v.cons.on, not(v.newConn), v.tool.step == "none",
    val p = { mv: v.mv + 1, num: v.cons.pos, lid: v.lid }
    v' = { ...v, path: "new", newConn: true, cons: { ...v.cons, on: false }, mv: p.mv, pc: p, mvAt: p, oldTps: v.want,
      req: { on: v.present, tps: v.want }, movedAt: v.mbox.length() },
  }
  // The move with the read service's first list, no step of another program in between.
  action vtoNew: bool = vmove.then(vrsDecide).then(vrsList)
  // Point 13. First the path; the session goes on on the new path until its last connection there ends.
  action vbackPath: bool = all {
    v.path == "new", v.tool.step == "none",
    v' = { ...v, path: "old", gfl: false,
      tool: { ...NOTOOL, step: "reads", todo: if (FAULT == "record-first") ["R", "N", "F"] else ["F", "N", "R"] } },
  }
  action vnewEnd: bool = all { v.newConn, v.path == "old", v' = { ...v, newConn: false } }
  // Then the tool reads, at the leaders: F, the place that fan-out has reached for the session (its mark while it is
  // behind; fault "slice-place" takes the slice's place); for a place or mark of an earlier stay fan-out answers with
  // the move's start from the record of moves (fault RS2 takes the mark); N, the number of its newest copy; R, its
  // record.
  def markBase: int = if (v.fan.stay != v.mv and FAULT != "mark-of-earlier-stay") v.mvAt.num else v.fan.pos
  def readOne(t: VTool, r: str): VTool =
    if (r == "F") { ...t, f: if (FAULT == "slice-place") v.slice else markBase }
    else if (r == "N") { ...t, n: v.mbox.length() }
    else { ...t, rp: v.rec.place, fin: v.rec.fin }
  action vtoolRead: bool = all {
    v.tool.step == "reads", v.tool.todo != [],
    v' = { ...v, tool: { ...readOne(v.tool, v.tool.todo.head()), todo: v.tool.todo.tail() } },
  }
  // The place is right after the last message that the session has finished; with nothing unfinished, right after the
  // place that fan-out has reached for it. Fault "fanout-place" always takes fan-out's place.
  def vstart: int = if (FAULT == "fanout-place" or v.tool.n == v.tool.rp) v.tool.f + 1 else v.tool.fin + 1
  // Then the list ends: the end has a place, and fan-out copies nothing for the session after it (`ended: move`). Fault
  // "own-place" stops at the place fan-out has reached; fault "mark-ends-at-once" ends a standing mark now, not when
  // the slice has passed the end.
  action vend: bool = all {
    v.tool.step == "reads", v.tool.todo == [],
    val n = v.last + 1
    v' = { ...v, last: n,
      log: replaced(v.log).put(n, { kind: "end", cw: v.mv, tp: "", tps: Set(), from: -1, flid: 0, gone: false, el: v.lid,
        t: v.now, lt: -1, gb: false }),
      fan: { ...v.fan, endAt: if (FAULT == "own-place") v.fan.pos + 1 else n,
        behind: v.fan.behind and FAULT != "mark-ends-at-once" },
      tool: { ...v.tool, step: "ended", start: vstart } },
  }
  // Then the old side serves: the listener makes its consumer at the stored place.
  action vserves: bool = all {
    v.tool.step == "ended", not(v.newConn),
    v' = { ...v, cons: { on: true, pos: v.tool.start - 1 }, tool: NOTOOL },
  }
  // The whole move back, with no step of another program in between.
  action vback: bool =
    vbackPath.then(vtoolRead).then(vtoolRead).then(vtoolRead).then(vend).then(vnewEnd).then(vserves)

  // ---- Properties ----
  // Each message in the log has been shown; the host showed them in the log's order.
  def shownSet: Set[int] = v.shown.foldl(Set(), (s, q) => s.union(Set(q)))
  val VAllShown: bool = 1.to(v.last).forall(q => ent(q).kind != "msg" or shownSet.contains(idOf(q)))
  val VOrder: bool = v.shown.indices().forall(i => i == 0 or v.shown[i - 1] < v.shown[i])
  def copyPastEnd: bool = v.fan.endAt >= 0 and v.mbox.indices().exists(i => v.mbox[i].m > v.fan.endAt)

  // What the present stay owes the session: a message after the move's start and before the stay's end, of a topic
  // that the list in force at it names and the stay's newest list still names, and that came while a list stood, or
  // before the stay's first list was written (that list counts from the start place).
  def afterStart(q: int): bool = ent(q).el > v.pc.lid or (ent(q).el == v.pc.lid and q > v.pc.num)
  def stayEnd: int = firstOf(1.to(v.last).filter(p => ent(p).kind == "end" and ent(p).cw == v.mv))
  def inForce(q: int): int =
    val below = stayLists.filter(p => p < q)
    if (below == Set()) firstOf(stayLists) else newestOf(below)
  def owed(q: int): bool =
    ent(q).kind == "msg" and stayLists != Set() and afterStart(q) and (stayEnd == 0 or q < stayEnd) and
    ent(inForce(q)).tps.contains(ent(q).tp) and ent(newestOf(stayLists)).tps.contains(ent(q).tp) and
    ((ent(q).gb and q < firstOf(stayLists)) or (ent(q).lt >= 0 and ent(q).t < ent(q).lt + AGE))
  // Fan-out has handled q for the present stay: its row is of this stay, and its mark or the slice lies at or above q.
  def passed(q: int): bool = v.fan.stay == v.mv and q <= (if (v.fan.behind) v.fan.pos else v.slice)
  def copied(q: int): bool = v.mbox.indices().exists(i => v.mbox[i].id == idOf(q) and v.mbox[i].cw == v.mv)
  def toldFor(q: int): bool = v.told.exists(g => g.lo < q and q <= g.hi and ent(q).el <= g.lid)
  // A message that the stay owes and that the log still holds is copied once fan-out has passed it, a gap or not.
  val MovedStandingCopied: bool =
    1.to(v.last).forall(q => not(owed(q) and passed(q) and q >= v.lfirst) or copied(q))
  // One that fan-out passed without a copy is in a gap told to the session.
  val MovedNoSilentLoss: bool = 1.to(v.last).forall(q => not(owed(q) and passed(q) and not(copied(q))) or toldFor(q))
  // No copy of mail from before its topic's follow comes from a second take of a start place that fan-out's bucket
  // still held.
  val NoEarlyFollowMail: bool = not(v.gearly)
  // No list brings back a topic that the host ended after it saved the word of this move.
  val TopicStaysEnded: bool = not(v.gtopic)
  // R1: a list applies from its own place. A copy of the present stay of a message that the log still holds is one
  // that the stay's list in force at that message asks for.
  def unasked(c: VCopy): bool =
    c.cw == v.mv and sameEntry(c) and stayLists != Set() and not(ent(inForce(c.m)).tps.contains(ent(c.m).tp))
  val MovedNoUnaskedCopy: bool = v.mbox.indices().forall(i => not(unasked(v.mbox[i])))
  val movedChecks: bool =
    MovedStandingCopied and MovedNoSilentLoss and NoEarlyFollowMail and TopicStaysEnded and MovedNoUnaskedCopy
}

module wayAMovesRuns {
  import wayAMoves.*

  // Each step that cannot happen is left out, so that a fault's run ends where the form's run goes on.
  action vfollowOr: bool = if (v.own.on and v.own.todo != []) vfollowStep else all { v' = v }
  action vbackOr: bool =
    if (v.own.on and v.own.todo == [] and v.fan.behind and v.fan.pos < v.slice) vbackStep else all { v' = v }
  action vreadOr: bool =
    if (v.newConn and v.present and v.rec.cw == v.mv and v.rec.place < v.mbox.length()) vread else all { v' = v }
  action vsliceOr: bool = if (v.own.on and v.own.todo == [] and v.slice < v.last) vsliceStep else all { v' = v }
  // After the slice meets a list: the steps of its start place, and the read-back up to the slice's place.
  action vcatchUp: bool =
    vfollowOr.then(vfollowOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr)
  // Fan-out handles the whole log (up to eight entries).
  action vfan: bool = vsliceOr.then(vcatchUp)
  action vfanAll: bool = vfan.then(vfan).then(vfan).then(vfan).then(vfan).then(vfan).then(vfan).then(vfan)
  def hasCopy(q: int): bool = v.mbox.indices().exists(i => v.mbox[i].m == q and v.mbox[i].cw == v.mv)

  // M1: on the new path, back to the listener while one copy is unfinished, and onto the new path again. Messages 1, 2
  // on the old path; the move's list at 3; 4, 5 copied and finished; 6 copied, unfinished; the end at 7; 8 on the old
  // path; the second move's list at 9; 10 on the new path.
  action thereBackAgain: bool =
    vinit.then(vpublish).then(vpublish).then(vdeliverOld).then(vdeliverOld)
      .then(vtoNew).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep)
      .then(vread).then(vread)
      .then(vpublish).then(vsliceStep)
      .then(vback).then(vdrainOld).then(vpublish).then(vdrainOld)
      .then(vtoNew).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vread)
  run thereBackAgainCaseTest = thereBackAgain.expect(VAllShown and VOrder and v.shown == [1, 2, 4, 5, 6, 8, 10])
  // Fault "fanout-place" (M1): the old side begins after fan-out's place, past copy 6, which the session had not
  // finished.
  run fanoutPlaceTest = thereBackAgain.expect(not(VAllShown))

  // M5: the tool's reads, with a copy that fan-out makes after the second read. The form reads F, N, R: the copy of 3
  // is unfinished in no read, so the old side begins after F and delivers 3. Fault "record-first" reads R, N, F: F
  // already covers the copy of 3, nothing counts as unfinished, and the old side begins after 3.
  action readOrder: bool =
    vinit.then(vtoNew).then(vpublish).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vpublish).then(vsliceStep).then(vtoolRead)
      .then(vend).then(vnewEnd).then(vserves).then(vdrainOld)
  run readOrderCaseTest = readOrder.expect(VAllShown and VOrder)
  run recordFirstTest = readOrder.expect(not(VAllShown))

  // M3 (42f83ce3, 9dc2e026): on the first stay a former owner copies 2, 3 and 4 by the list at 1 without writing the
  // slice's place, and keeps its copy of 5 in flight; the session finishes 2. Back: the old side begins at 3 and
  // delivers it. The second move starts at 3, with its list at 7; the late copy of 5 lands right after the session's
  // place. The form: it does not count, fan-out copies 4 and 5 anew from the start place, and the read service passes
  // over the late copy.
  action lateAfterMove: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vownerCopies(2)).then(vownerCopies(3)).then(vownerCopies(4)).then(vlateMake(5)).then(vread)
      .then(vback).then(vdeliverOld)
      .then(vtoNew).then(vlateLand)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vcatchUp)
      .then(vreadOr).then(vreadOr).then(vreadOr).then(vreadOr)
  run lateAfterMoveCaseTest = lateAfterMove.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  // Fault "came-with-ignored": the late copy counts, fan-out takes 4 and 5 as there already, and 4 is never shown.
  run cameWithIgnoredTest = lateAfterMove.expect(not(VAllShown))
  // Fault "library-takes-late": fan-out keeps the rule, but the library hands the late copy of 5 to the host before 4.
  run libraryTakesLateTest = lateAfterMove.expect(not(VOrder))
  // Fault RS3 "row-present-change" (draft v101, row 3 of INFRA-8632 81d4fa47): the row takes the session's present
  // change from the late copy of 5; fan-out skips 4 and 5, and 4 is never shown.
  run rowPresentChangeTest = lateAfterMove.expect(not(VAllShown))
  // 9dc2e026's fifth case: the same late copy when the session is not behind after its move (nothing owed before its
  // list): the old side delivered 2 to 5 before the second move, which starts at 6; the late copy of 5 lands, and 8
  // comes later.
  action lateNotBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vownerCopies(2)).then(vownerCopies(3)).then(vownerCopies(4)).then(vlateMake(5)).then(vread)
      .then(vback).then(vdrainOld)
      .then(vtoNew).then(vlateLand).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vcatchUp).then(vsliceStep).then(vread).then(vread)
  run lateNotBehindCaseTest = lateNotBehind.expect(VAllShown and VOrder and not(v.fan.behind))

  // T1: the session is suspended on the new path (its mark at 2) while 3 and 4 come; it moves back with them owed.
  // The old side begins at the mark.
  action backOwed: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdrainOld)
  run backOwedCaseTest = backOwed.expect(VAllShown and VOrder and v.shown == [2, 3, 4])
  // Fault "slice-place" (T1): F is the slice's place, and 3 and 4 are never shown.
  run slicePlaceTest = backOwed.expect(not(VAllShown))

  // M2: the slice is behind the end's place when the end is written: the tool reads (F = 2), then 3 and 4 come, the
  // end lands at 5, and only then the slice passes 3 to 6; fan-out copies 3 and 4 and stops at the end, so 6 gets no
  // copy. The old side begins after F and delivers 3, 4 and 6 again; the host hides the second 3 and 4.
  action endBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vtoolRead).then(vpublish).then(vpublish).then(vend)
      .then(vpublish).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vreadOr).then(vreadOr)
      .then(vnewEnd).then(vserves).then(vdrainOld)
  run endBehindCaseTest =
    endBehind.expect(VAllShown and VOrder and not(copyPastEnd) and v.mbox.length() == 3 and v.shown == [2, 3, 4, 6])
  // Faults "own-place" and "copies-past-end" (M2) cannot break VAllShown or VOrder here: the old side begins at or
  // below F, which the tool read before the end, so it delivers whatever fan-out does not copy past F, and a copy past
  // the end is either never read or hidden by the host. These runs show each fault's effect on the properties that
  // hold; on the form the effect is absent and they fail.
  run ownPlaceTest = endBehind.expect(VAllShown and VOrder and v.mbox.length() == 1)
  run copiesPastEndTest = endBehind.expect(VAllShown and VOrder and copyPastEnd)

  // M4: the session is suspended (mark at 2) and moves back; its mark ends only when the slice passes the end at 5.
  action markAtBack: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vback)
  run markAtBackCaseTest =
    markAtBack.expect(v.fan.behind).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vdrainOld).expect(not(v.fan.behind) and VAllShown and VOrder)
  // Fault "mark-ends-at-once" (M4) cannot break VAllShown or VOrder either: the old side begins at the mark, read before
  // the end. The run shows the mark gone before the slice reaches the end, with every message shown.
  run markEndsAtOnceTest = markAtBack.then(vdrainOld).expect(not(v.fan.behind) and v.slice < 5 and VAllShown and VOrder)

  // Row 3 of INFRA-8632 81d4fa47 (draft v96 point 2): a session moves over, back and over again. The first stay: the
  // list at 1, copies of 2 to 5, the session finishes 2. Back: the old side begins at 3 and delivers it. The second
  // stay starts at 3 with its list at 7: fan-out takes the start place, copies 4 and 5 anew, and the session reads
  // them.
  action overBackOver: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread)
      .then(vback).then(vdeliverOld)
      .then(vtoNew).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vreadOr).then(vreadOr)
  run overBackOverCaseTest = overBackOver.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  // Fault RS1 row-of-earlier-stay: fan-out's skip takes the first stay's copies of 4 and 5 as there already, which the
  // read service passes over; 4 and 5 are never shown.
  run rowOfEarlierStayTest = overBackOver.expect(not(VAllShown))
  // With a session that is behind when it goes back (INFRA-8537's 64a0c416): the first stay copies 2 to 4, the
  // session finishes 2 and is suspended with its mark at 4 while 5 and 6 come. Back: the old side begins at 3 and
  // delivers it. The second move starts at 3 (list at 8) while the first stay's mark (4) still stands.
  action behindBack: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdeliverOld).then(vtoNew)
  // The tool on a quick way back reads F as the move's start (3), and the old side delivers 4, 5 and 6.
  action quickBack: bool = behindBack.then(vback).then(vdrainOld)
  run quickBackCaseTest = quickBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  // Fault RS2 mark-of-earlier-stay: F is the old mark (4), and the old side begins at 5; 4 is never shown.
  run quickBackMarkTest = quickBack.expect(not(VAllShown))
  // A new owner takes the start place of the second move from its list, and its read-back copies 4, 5 and 6.
  action ownerBack: bool =
    behindBack.then(vstop).then(vtakeover).then(vcatchUp).then(vreadOr).then(vreadOr).then(vreadOr)
  run ownerBackCaseTest = ownerBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  // Fault RS2: the new owner keeps the standing mark (4), and 4 is never copied.
  run ownerBackMarkTest = ownerBack.expect(not(VAllShown))
  // INFRA-7177's 30944496, taken by INFRA-8633: the place passes a list entry before the row names it. The move's
  // list at 1 follows A and B; the host saves the word; B's message 2 is copied; the session ends B (list at 3, A
  // alone). The slice passes 3, the owner stops, and a new owner takes over with no newer list after 3; B's message 4
  // comes. The form: the row names 3, and 4 gets no copy. Fault "place-before-list-row": the row still names 1, the
  // new owner goes on by it, and 4 is copied though B has ended: MovedNoUnaskedCopy breaks, since list 3, in force at
  // 4, does not follow B.
  action endedBeforeRow: bool =
    vinitWith(Set("A", "B")).then(vtoNew).then(vsave).then(vsliceStep).then(vcatchUp)
      .then(vpublishOn("B")).then(vsliceStep).then(vstate(Set("A"))).then(vrsDecide).then(vrsList)
      .then(vsliceStep).then(vstop).then(vtakeover).then(vpublishOn("B")).then(vsliceStep)
  run endedBeforeRowCaseTest = endedBeforeRow.expect(movedChecks and v.fan.lst.num == 3 and hasCopy(2) and not(hasCopy(4)))
  run placeBeforeListRowTest =
    endedBeforeRow.expect(not(MovedNoUnaskedCopy) and MovedStandingCopied and v.fan.lst.num == 1 and hasCopy(4))

  // ---- The start place at a move (INFRA-8632 60f02bf0 to 48d91462) ----
  // Messages 1 to 4 come on the old path, which delivers none of them; the move starts at 0, and its first list
  // stands at 5. Fan-out's slice meets the list.
  action owed4: bool = vinit.then(vpublish).then(vpublish).then(vpublish).then(vpublish).then(vtoNew)
  action atList: bool = owed4.then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
  def allCopied(s: Set[int]): bool = s.forall(q => hasCopy(q))
  // A new owner after a stop.
  action anew: bool = vstop.then(vtakeover).then(vcatchUp)
  // 8be533dc and 48d91462: the owner stops after its first step of the start place, between the mark and the note.
  // The next owner finds no note, takes the start place again, and copies 1 to 4.
  action stopFirstStep: bool = atList.then(vfollowStep).then(anew).then(vfanAll)
  run stopMarkNoteCaseTest = stopFirstStep.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  // Fault "note-first": the first step was the note. The next owner takes the start place as taken, finds no mark,
  // and goes on from the list: 1 to 4 are never copied, and nobody is told.
  run noteFirstTest = stopFirstStep.expect(not(MovedStandingCopied) and not(MovedNoSilentLoss))
  // Stopped between the note and the first copy: the next owner finds the note and the mark, and reads back from it.
  action stopNoteCopy: bool = atList.then(vfollowStep).then(vfollowStep).then(anew).then(vfanAll)
  run stopNoteCopyCaseTest = stopNoteCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  // Stopped after the first copy.
  action stopAfterCopy: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(anew).then(vfanAll)
  run stopAfterCopyCaseTest = stopAfterCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4)
  // Then, stopped after the first copy and after two more, fan-out's bucket comes back empty: the next owner finds no
  // row, takes the start place again, passes over what the newest copy (3) covers and copies 4; the session hears of a
  // gap up to the list (the one look).
  action bucketAfterCopies: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(vstop).then(vtakeover).then(vbackStep)
      .then(vbackStep).then(vbucketLost).then(vtakeover).then(vcatchUp).then(vfanAll)
  run bucketAfterCopiesCaseTest =
    bucketAfterCopies.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4 and
      v.told.exists(g => g.why == "bucket"))
  // Fault "newest-copy-decides": the newest copy names the move, so the next owner takes the start place as taken and
  // goes on from the list: 4 is never copied, though the log holds it (the gap is told).
  run newestCopyDecidesTest = bucketAfterCopies.expect(not(MovedStandingCopied) and MovedNoSilentLoss)

  // fe8cdaa1: the read service stops between its record write and its list write. The library asks again; the record
  // names the move with the word, so the list is still the first and carries `from`.
  action recordStop: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vpublish).then(vmove)
      .then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)
  run recordStopCaseTest = recordStop.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and ent(5).from == 0)
  // Fault "no-line-two": the record names the move, so the session counts as away long: no `from`, a gap, and 1 to 4,
  // which the log holds, are never copied.
  run noLineTwoTest = recordStop.expect(not(MovedStandingCopied) and ent(5).from == -1)

  // b53bee06 point 2: a second stop after a noted gap. Message 1 at hour 0, 2 at hour 50, the move at hour 50 from 0;
  // the record write, a stop; at hour 80 message 1 has ended, the retry notes the gap up to 1 (a record write) and
  // stops again; the third try still finds the word, and the list carries `from`: 2 is copied, the gap is told.
  action gapStop: bool =
    vinit.then(vpublish).then(vhours(50)).then(vpublish).then(vmove).then(vrsDecide).then(vrsStop)
      .then(vhours(30)).then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)
  run gapStopCaseTest = gapStop.expect(movedChecks and hasCopy(2) and ent(3).from == 0 and toldFor(1))
  // Fault "word-next-write": the noted gap's write took the word out, so the third try counts as away long: 2 is
  // never copied.
  run wordNextWriteTest = gapStop.expect(not(MovedStandingCopied) and ent(3).from == -1)

  // b53bee06 point 1: an agent that slept through its move signs in after 100 hours. Message 1 at hour 0, the move,
  // 2 at hour 40, 3 at hour 80; at hour 100 the first list: the record, the copies and the word name no move, so it
  // is the first, with `from`; 1 has ended (a gap), 2 and 3 are copied and read.
  action sleeper: bool =
    vinit.then(vpublish).then(vleave).then(vmove).then(vhours(40)).then(vpublish).then(vhours(40)).then(vpublish)
      .then(vhours(20)).then(vreturn).then(vrsDecide).then(vrsList).then(vfanAll).then(vreadOr).then(vreadOr)
  run sleeperCaseTest =
    sleeper.expect(movedChecks and ent(4).from == 0 and allCopied(Set(2, 3)) and toldFor(1) and v.shown == [2, 3])

  // INFRA-7180's case (53b210ef): a session moved, following A and B; the host saves the word; the first record
  // write after the list takes the word out; the session ends B (list 2, which keeps `from`) and is away 120 hours.
  // A message of A at hour 60 (3) is copied, one of B (4) is not, and one of A at hour 119 (5) is not: the list
  // ended at hour 72. At its sign-in (list 6) the record names the move without the word: no `from`, the gap is
  // told, and B stays ended.
  action away120: bool =
    vinitWith(Set("A", "B")).then(vtoNew).then(vsave).then(vfanAll).then(vrsClose)
      .then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vsave).then(vfanAll).then(vleave)
      .then(vhours(60)).then(vpublishOn("A")).then(vpublishOn("B")).then(vfanAll)
      .then(vhours(59)).then(vpublishOn("A")).then(vfanAll)
      .then(vhours(1)).then(vreturn).then(vrsDecide).then(vrsList).then(vfanAll).then(vreadOr).then(vreadOr)
  run away120CaseTest =
    away120.expect(movedChecks and hasCopy(3) and not(hasCopy(4)) and not(hasCopy(5)) and ent(6).from == -1 and
      ent(6).tps == Set("A") and v.told.exists(g => g.why == "away" and g.lo < 5 and 5 <= g.hi) and v.shown == [3])
  // Fault "old-topics-always": the list at the sign-in adds the old side's topics though the word names the move, and
  // B comes back.
  run oldTopicsAlwaysTest = away120.expect(not(TopicStaysEnded) and ent(6).tps == Set("A", "B"))

  // 48d91462: fan-out stands still; the agent's first list stands and its host saves the word; the log and the
  // records come back from a backup after the move and before the list. The word names the old log's identity, so it
  // does not count: the next list is the first again, with `from` under the old identity, and 1 to 3 are copied.
  action restoreFirst: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vmove).then(vbackup).then(vrsDecide).then(vrsList)
      .then(vsave).then(vrestore).then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
  run restoreFirstCaseTest =
    restoreFirst.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(4).from == 0 and ent(4).flid == 1 and v.lid == 2)
  // Fault "word-any-identity": the word counts, the session counts as away long, and 1 to 3 are never copied.
  run wordAnyIdentityTest = restoreFirst.expect(not(MovedStandingCopied) and ent(4).from == -1)

  // b53bee06 point 3: the backup is from before the move's start. Message 1, the backup, 2 and 3, which the old side
  // delivers; the move from 3; the log comes back with 1 alone, so a new message takes number 2 and the list 3, with
  // `from` 3 under the old identity. Fan-out begins at the restored end (1), and copies the new message.
  action restoreBeforeMove: bool =
    vinit.then(vpublish).then(vbackup).then(vpublish).then(vpublish).then(vdeliverOld).then(vdeliverOld)
      .then(vdeliverOld).then(vmove).then(vrestore).then(vpublish).then(vrsDecide).then(vrsList).then(vfanAll)
  run restoreBeforeMoveCaseTest = restoreBeforeMove.expect(movedChecks and hasCopy(2) and ent(3).from == 3)
  // Fault "start-from-record": the record of moves came back from before the move and names none, so fan-out takes no
  // start place and the new message is never copied.
  run startFromRecordTest = restoreBeforeMove.expect(not(MovedStandingCopied))
  // Fault "from-number-raw": fan-out begins at `from`'s number (3) under the new identity, past the new message.
  run fromNumberRawTest = restoreBeforeMove.expect(not(MovedStandingCopied))

  // 60f02bf0's second fault: the second list of a stay (a renewal) is written while the slice is behind both; the
  // first is replaced on the list subject, so the slice meets the second alone, which keeps `from`: 1 to 3 are copied.
  action renewedBehind: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vtoNew).then(vstate(Set("A"))).then(vrsDecide)
      .then(vrsList).then(vfanAll)
  run renewedBehindCaseTest = renewedBehind.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(5).from == 0)
  // Fault "later-list-no-from": the second list has no `from`; fan-out begins at its place, and 1 to 3 are never
  // copied, with nobody told.
  run laterListNoFromTest = renewedBehind.expect(not(MovedStandingCopied) and not(MovedNoSilentLoss))

  // b53bee06 point 4 and 0d28aee9: a quiet agent follows A; a message of B (1) before its move, its first list (2),
  // another of B (3); then it follows B (list 4, which keeps `from`), and a third of B (5) comes. The row's note
  // names the move, so fan-out takes no start place again: only 5 is copied.
  action followLater: bool =
    vinit.then(vpublishOn("B")).then(vtoNew).then(vsave).then(vfanAll).then(vpublishOn("B"))
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList).then(vsave).then(vfanAll)
      .then(vpublishOn("B")).then(vfanAll)
  run followLaterCaseTest = followLater.expect(movedChecks and not(hasCopy(1)) and not(hasCopy(3)) and hasCopy(5))
  // Fault "row-lacks-note": the second list makes fan-out take the start place again, by the list that names B, and
  // 1 and 3 are copied: mail from before the follow.
  run rowLacksNoteTest = followLater.expect(not(NoEarlyFollowMail) and hasCopy(1))

  // B's message 1 predates its follow; A's message 2 is owed. Fan-out marks from 0 by first list 3 (A), but has not
  // written its note when list 4 (A, B) lands. The takeover keeps the mark's list below 4, then uses list 4 from 4 on.
  action followBetweenMarkNote: bool =
    vinit.then(vpublishOn("B")).then(vpublish).then(vtoNew).then(vsave)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vfollowStep)
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList)
      .then(vstop).then(vtakeover).then(vfollowStep).then(vfollowStep)
      .then(vbackStep).then(vbackStep).then(vbackStep).then(vsliceStep)
  run followBetweenMarkNoteCaseTest =
    followBetweenMarkNote.expect(NoEarlyFollowMail and MovedStandingCopied and MovedNoSilentLoss
      and not(hasCopy(1)) and hasCopy(2))
  run takeoverByNewestListTest =
    followBetweenMarkNote.expect(not(NoEarlyFollowMail) and MovedStandingCopied and MovedNoSilentLoss
      and hasCopy(1) and hasCopy(2))
}

// Item H, the way back, as draft v18 has it (dispatch://INFRA-7053/artifact/session-mail-draft-md@v18, point 13; with
// INFRA-6722's decision 07478696, INFRA-8537's additions e56f78cb and INFRA-8632's count rule f0424601). X goes back:
// - The old side serves X under its own name alone, from right after the last message that X finished (fan-out's place
//   if nothing is unfinished), never before X's last sign-in over a handover. Where a handover stands over X, it begins
//   at the end's own place and serves only once the end stands. It serves only after the letter.
// - The count takes everything unread that the old side does not bring, over every mailbox that X reads, its own
//   included: all mail of others, and X's own below the old side's start. It is good only once fan-out has passed the
//   end: the read service answers "not known yet" before that, and the tool asks again for at most a minute, then
//   writes what it has. Without a good count the letter says "there may be unread mail of sessions that you replaced",
//   unless the tool can show from the log that X has none. Where the end covers a handover, the letter also names the
//   session that the mail went to and since when.
// - After X's end, a handover that leads to X ends the chain before it (rule 3, and 4425f625).
// Sessions A, B and X; one slice, whose copies may lag; the chain as it stands at each message's place; each mailbox is
// read, from one handled place, by the present session at its chain's end. Left out: rights, renewals, ageing, marks,
// a restore, a handover or sign-in between the tool's reading and the end, and the "only count" request before the
// start.
module wayAWayBack {
  import waFault.*

  // A log entry: a session's own list, a handover to `to`, an end by a move back, or a direct message to `sess`.
  type BEnt = { kind: str, sess: str, to: str }
  // The letter: given, a complete count (the messages), the names covered without a count or all of them ("there may
  // be"), and where the end covers a handover, the session that the mail went to and since when.
  type BWord = { given: bool, counted: Set[int], cover: Set[str], coverAll: bool, wentTo: str, since: int }
  type B = {
    log: int -> BEnt, last: int,
    fp: int, fanUp: bool,                   // fan-out's next place in the log; whether it keeps up
    box: str -> List[int], hd: str -> int,  // each mailbox's copies (the messages' places) and its handled place
    dlv: Set[(int, str)],                   // (message, agent) delivered, from a mailbox or by the old side
    mover: str,                             // "" until the tool reads for the move back
    reads: Set[str],                        // the mailboxes that the mover read at the tool's reading, its own included
    hpos: int,                              // the handover that stood over the mover at the reading (0: none)
    mayHave: bool,                          // the tool cannot show from the log that the mover has none
    ostart: int, op: int,                   // the old side's start (-1: it waits for the end) and its next place
    endAt: int,                             // the end's place (-1: owed)
    asks: int, word: BWord,
  }
  var wb: B

  pure val BS = Set("A", "B", "X")
  pure val NOWORD: BWord = { given: false, counted: Set(), cover: Set(), coverAll: false, wentTo: "", since: 0 }
  pure val MAXASKS = 6 // one minute of answers after 10 s each
  pure def bmax(a: int, b: int): int = if (a > b) a else b
  def bent(p: int): BEnt = wb.log.get(p)
  // n's entry that counts at place q: its newest list, handover or end below q (0: none).
  def entryAt(n: str, q: int): int =
    1.to(q - 1).fold(0, (a, p) => if (p > a and bent(p).sess == n and bent(p).kind != "msg") p else a)
  def kindOf(e: int): str = if (e == 0) "none" else bent(e).kind
  // Where an end by a move ends a chain, the copy goes into the mailbox of the session that the message names, for a
  // chain of every length (INFRA-6722, dispatch://INFRA-7053/comment/3b9fd4c2-5769-4534-a76c-a9706d0b7d4d). Faults:
  // "link-before-dead" copies to the link before the dead one (rule 3's older reading); "after-end-to-h" into the
  // mailbox of the session that went back; "after-end-nobody" nowhere.
  def atEnd(start: str, cur: str, nxt: str): str =
    if (FAULT == "after-end-to-h") nxt else if (FAULT == "after-end-nobody") "" else if (FAULT == "link-before-dead") cur
    else start
  // The mailbox that a message of n at place q goes to (rule 7), "" for none (n is back on the old path: the
  // listener's). A handover leads on to its target's entry; a handover older than it, or an end by a move, ends the
  // chain before it (rule 3). With three sessions a third handover leads back to an older entry.
  def chainEnd(n: str, q: int): str =
    val e0 = entryAt(n, q)
    val t1 = if (kindOf(e0) == "hand") bent(e0).to else n
    val e1 = entryAt(t1, q)
    val t2 = if (kindOf(e1) == "hand") bent(e1).to else t1
    val e2 = entryAt(t2, q)
    if (kindOf(e0) == "mend") ""
    else if (kindOf(e0) != "hand") n
    else if (kindOf(e1) == "mend") atEnd(n, n, t1)
    else if (kindOf(e1) != "hand") t1
    else if (e1 < e0) n
    else if (kindOf(e2) == "mend") atEnd(n, t1, t2)
    else if (kindOf(e2) != "hand") t2
    else if (e2 < e1) (if (FAULT == "link-before-dead") t1 else n)
    else t2
  // The chain by its handovers alone, whatever the ends.
  def rawNext(n: str, q: int): str = if (kindOf(entryAt(n, q)) == "hand") bent(entryAt(n, q)).to else n
  def reachesTo(n: str, x: str, q: int): bool = n != x and (rawNext(n, q) == x or rawNext(rawNext(n, q), q) == x)
  def lastBefore(n: str, x: str, q: int): str =
    if (n != x and rawNext(n, q) == x) n else if (reachesTo(n, x, q)) rawNext(n, q) else ""
  // Who reads mailbox y now: the session at its chain's end while it is present on the new path; nobody where the chain
  // ends at a replaced session, or at the mover, whose last new-path connection ended before the tool's reading.
  def reader(y: str): str =
    val r = chainEnd(y, wb.last + 1)
    if (r == "" or r == wb.mover) "" else if (kindOf(entryAt(r, wb.last + 1)) != "list") "" else r
  def copyMsg(bx: str -> List[int], e: BEnt, p: int): str -> List[int] =
    if (e.kind == "msg" and chainEnd(e.sess, p) != "") bx.set(chainEnd(e.sess, p), bx.get(chainEnd(e.sess, p)).append(p))
    else bx
  def unreadIn(y: str): Set[int] = wb.box.get(y).indices().filter(i => i >= wb.hd.get(y)).map(i => wb.box.get(y)[i])
  def unreadOver(ys: Set[str]): Set[int] = ys.fold(Set(), (s, y) => s.union(unreadIn(y)))
  def holders(p: int): Set[str] = BS.filter(y => wb.box.get(y).indices().exists(i => wb.box.get(y)[i] == p))
  def lastFinished(x: str): int = if (wb.hd.get(x) == 0) 0 else wb.box.get(x)[wb.hd.get(x) - 1]
  // x's last sign-in over a handover, as the log shows it (0: none).
  def signinOver(x: str): int =
    1.to(wb.last).fold(0, (a, p) =>
      if (p > a and bent(p).sess == x and bent(p).kind == "list" and kindOf(entryAt(x, p)) == "hand") p else a)

  action binit: bool = wb' = {
    log: Map(1 -> { kind: "list", sess: "A", to: "" }, 2 -> { kind: "list", sess: "B", to: "" },
      3 -> { kind: "list", sess: "X", to: "" }),
    last: 3, fp: 4, fanUp: true, box: BS.mapBy(s => []), hd: BS.mapBy(s => 0), dlv: Set(), mover: "", reads: Set(),
    hpos: 0, mayHave: false, ostart: -1, op: -1, endAt: -1, asks: 0, word: NOWORD,
  }
  // An entry lands at the log's end; a fan-out that keeps up copies it at once.
  action bappend(e: BEnt): bool =
    val q = wb.last + 1
    val sync = wb.fanUp and wb.fp == q
    wb' = { ...wb, log: wb.log.put(q, e), last: q, fp: if (sync) q + 1 else wb.fp,
      box: if (sync) copyMsg(wb.box, e, q) else wb.box }
  action bfan1: bool = all { wb.fp <= wb.last, wb' = { ...wb, fp: wb.fp + 1, box: copyMsg(wb.box, bent(wb.fp), wb.fp) } }
  action bfanAll: bool = wb' = { ...wb, fp: wb.last + 1, fanUp: true,
    box: range(wb.fp, wb.last + 1).foldl(wb.box, (bx, p) => copyMsg(bx, bent(p), p)) }
  action bfanStop: bool = all { wb.fanUp, wb' = { ...wb, fanUp: false } }
  action bfanUp: bool = all { not(wb.fanUp), wb' = { ...wb, fanUp: true } }
  action bmsg(n: str): bool = bappend({ kind: "msg", sess: n, to: "" })
  // A handover of s to h (rule 2): over s's own list, to a session present on the new path; neither is the mover once
  // the tool has read.
  action bhand(s: str, h: str): bool = all {
    s != h, s != wb.mover, h != wb.mover,
    kindOf(entryAt(s, wb.last + 1)) == "list", kindOf(entryAt(h, wb.last + 1)) == "list",
    bappend({ kind: "hand", sess: s, to: h }),
  }
  // A sign-in of s over a handover (rule 5), or on the new path again after a move back.
  action bsignin(s: str): bool = all {
    s != wb.mover, kindOf(entryAt(s, wb.last + 1)) != "list", bappend({ kind: "list", sess: s, to: "" }),
  }
  // Another session goes back; its own move is not checked here.
  action bbackOther(s: str): bool = all {
    s != wb.mover, kindOf(entryAt(s, wb.last + 1)) == "list", bappend({ kind: "mend", sess: s, to: "" }),
  }
  // The present session at mailbox y's chain's end handles its next copy.
  action bread(y: str): bool = all {
    reader(y) != "", wb.hd.get(y) < wb.box.get(y).length(),
    wb' = { ...wb, hd: wb.hd.set(y, wb.hd.get(y) + 1),
      dlv: wb.dlv.union(Set((wb.box.get(y)[wb.hd.get(y)], reader(y)))) },
  }
  // The tool's reading for x's move back. Fault "old-from-receipt" begins at x's own last receipt, below its last
  // sign-in over a handover; fault "old-before-end" serves without waiting for the end where a handover stands; fault
  // "wait-if-leads" waits only where the handover leads somewhere now.
  action btoolRead(x: str): bool =
    val q = wb.last + 1
    val e = entryAt(x, q)
    val stands = kindOf(e) == "hand"
    val start0 = if (wb.hd.get(x) < wb.box.get(x).length()) lastFinished(x) + 1 else wb.fp
    val si = signinOver(x)
    val waits = stands and FAULT != "old-before-end" and (FAULT != "wait-if-leads" or chainEnd(x, q) != x)
    val st = if (waits) -1 else if (FAULT == "old-from-receipt") start0 else bmax(start0, si)
    all {
      wb.mover == "", kindOf(e) == "list" or stands,
      wb' = { ...wb, mover: x, reads: BS.filter(y => chainEnd(y, q) == x).union(Set(x)), hpos: if (stands) e else 0,
        mayHave: stands or si > 0 or 1.to(wb.last).exists(p => bent(p).kind == "hand" and bent(p).to == x),
        ostart: st, op: st },
    }
  // The read service writes the end at the tool's request; where the old side waits, it begins at the end's place.
  action bend: bool =
    val q = wb.last + 1
    val sync = wb.fanUp and wb.fp == q
    all {
      wb.mover != "", wb.endAt < 0,
      wb' = { ...wb, log: wb.log.put(q, { kind: "mend", sess: wb.mover, to: "" }), last: q,
        fp: if (sync) q + 1 else wb.fp, endAt: q,
        ostart: if (wb.ostart < 0) q else wb.ostart, op: if (wb.ostart < 0) q else wb.op },
    }
  // What the count takes: each copy unread in a mailbox that the mover read, of a message below the end, of another
  // session or the mover's own below the old side's start. Faults: "own-before-signin" takes the mover's own only below
  // its last sign-in over a handover (v16's words); "count-own-name" takes the mover's own alone; "count-others-only"
  // leaves the mover's own out; "count-own-mailbox" looks for each session's mail in its own mailbox only;
  // "count-direct-only" leaves out the mailboxes that lead to the mover through an older link.
  def owedHere(p: int): bool = p < wb.endAt and (bent(p).sess != wb.mover or p < wb.ostart)
  def taken: Set[int] =
    if (FAULT == "own-before-signin")
      unreadOver(wb.reads).filter(p => p < wb.endAt and (bent(p).sess != wb.mover or p < signinOver(wb.mover)))
    else if (FAULT == "count-own-name") unreadOver(wb.reads).filter(p => owedHere(p) and bent(p).sess == wb.mover)
    else if (FAULT == "count-others-only") unreadOver(wb.reads).filter(p => owedHere(p) and bent(p).sess != wb.mover)
    else if (FAULT == "count-own-mailbox")
      wb.reads.fold(Set(), (s, y) => s.union(unreadIn(y).filter(p => owedHere(p) and bent(p).sess == y)))
    else if (FAULT == "count-direct-only")
      unreadOver(wb.reads.filter(y => y == wb.mover or rawNext(y, wb.endAt) == wb.mover)).filter(owedHere)
    else unreadOver(wb.reads).filter(owedHere)
  // The tool asks for the count. A good count needs the end and fan-out past it; else the read service answers "not
  // known yet" and the tool asks again, for at most a minute, and then writes what it has. Faults:
  // "count-before-passed" takes a count before fan-out passed the end as complete; "no-word" gives no letter at all;
  // "no-word-uncounted" none without a count; "uncounted-leads-only" names only the sessions that lead to the mover
  // now; "no-went-to" leaves out where the mail went.
  action bask(can: bool): bool =
    val q = wb.last + 1
    val complete = can and wb.endAt >= 0 and (wb.fp > wb.endAt or FAULT == "count-before-passed")
    val went = if (wb.hpos > 0 and FAULT != "no-went-to") bent(wb.hpos).to else ""
    val since = if (wb.hpos > 0 and FAULT != "no-went-to") wb.hpos else 0
    all {
      wb.mover != "", not(wb.word.given),
      if (not(complete) and can and wb.endAt >= 0 and wb.asks < MAXASKS) wb' = { ...wb, asks: wb.asks + 1 }
      else wb' = { ...wb, asks: wb.asks + 1, word:
        if (FAULT == "no-word") { ...NOWORD, given: true }
        else if (complete) { ...NOWORD, given: true, counted: taken, wentTo: went, since: since }
        else if (FAULT == "no-word-uncounted" or not(wb.mayHave)) { ...NOWORD, given: true }
        else if (FAULT == "uncounted-leads-only")
          { ...NOWORD, given: true, cover: BS.filter(y => reachesTo(y, wb.mover, q)), wentTo: went, since: since }
        else { ...NOWORD, given: true, coverAll: true, wentTo: went, since: since } },
    }
  // The old side delivers the log in order from its start, after the letter, under the mover's name alone; fault
  // "old-other-names" also serves the sessions whose mailboxes the mover read.
  def oldServes(p: int): bool =
    bent(p).kind == "msg" and (bent(p).sess == wb.mover or (FAULT == "old-other-names" and wb.reads.contains(bent(p).sess)))
  action bold: bool = all {
    wb.op >= 0, wb.op <= wb.last, wb.word.given,
    wb' = { ...wb, op: wb.op + 1, dlv: if (oldServes(wb.op)) wb.dlv.union(Set((wb.op, wb.mover))) else wb.dlv },
  }
  action boldAll: bool = all {
    wb.mover != "",
    wb' = if (wb.op < 0 or not(wb.word.given)) wb else { ...wb, op: wb.last + 1,
      dlv: wb.dlv.union(wb.op.to(wb.last).filter(p => oldServes(p)).map(p => (p, wb.mover))) },
  }

  // No message reaches two agents.
  val NoTwoAgents: bool = wb.dlv.forall(d => wb.dlv.forall(e => d._1 != e._1 or d._2 == e._2))
  // No silent loss on the way back: once the letter is out, the end stands and fan-out has passed it, each copy unread
  // in a mailbox that the mover read, of another session or its own below the old side's start, is counted in or
  // covered by the letter; where the end covers a handover, the letter names the session that the mail went to and
  // since when.
  def heard(p: int): bool = wb.word.coverAll or wb.word.counted.contains(p) or wb.word.cover.contains(bent(p).sess)
  val WordCovers: bool =
    not(wb.word.given and wb.endAt >= 0 and wb.fp > wb.endAt and wb.ostart >= 0) or and {
      unreadOver(wb.reads).filter(owedHere).forall(heard),
      wb.hpos == 0 or (wb.word.wentTo == bent(wb.hpos).to and wb.word.since == wb.hpos),
    }
  // Rule 3's older reading, kept as fault "link-before-dead": after the end, a message whose chain led to the mover lies
  // in the mailbox of the session whose handover leads to the mover.
  def afterEndChecked(p: int): bool =
    wb.endAt >= 0 and p > wb.endAt and p < wb.fp and bent(p).kind == "msg" and reachesTo(bent(p).sess, wb.mover, p)
  val AfterEndRule3: bool =
    1.to(wb.last).forall(p => not(afterEndChecked(p)) or holders(p) == Set(lastBefore(bent(p).sess, wb.mover, p)))
  // The rule (3b9fd4c2): "a message whose chain reaches a session on the old path lies in the mailbox of the session
  // that it names, and nowhere else".
  val AfterEndOwn: bool = 1.to(wb.last).forall(p => not(afterEndChecked(p)) or holders(p) == Set(bent(p).sess))
  // A message after the end is not stranded once a session on its chain has signed in since: it reached one of them,
  // or lies unread in a mailbox that such a session reads.
  def chainSince(p: int): Set[str] =
    Set(bent(p).sess, rawNext(bent(p).sess, p), rawNext(rawNext(bent(p).sess, p), p)).exclude(Set(wb.mover))
  def backSince(s: str, p: int): bool =
    entryAt(s, wb.last + 1) > p and kindOf(entryAt(s, wb.last + 1)) == "list"
  def reachableAfterEnd(p: int): bool = or {
    not(chainSince(p).exists(s => backSince(s, p))),
    chainSince(p).exists(s => wb.dlv.contains((p, s))),
    holders(p).exists(y => unreadIn(y).contains(p) and chainSince(p).contains(reader(y)) and backSince(reader(y), p)),
  }
  val AfterEndReachable: bool = 1.to(wb.last).forall(p => not(afterEndChecked(p)) or reachableAfterEnd(p))
  val WayBackHolds: bool = NoTwoAgents and WordCovers and AfterEndOwn and AfterEndReachable
  // A handover written while its holder's list does not stand (INFRA-6722's dead end: the holder died in between), so
  // that it can lead to an entry older than itself. The model's other handover needs the holder's list.
  action bhandNoList(s: str, h: str): bool = all {
    s != h, s != wb.mover, h != wb.mover, kindOf(entryAt(s, wb.last + 1)) == "list",
    bappend({ kind: "hand", sess: s, to: h }),
  }
  // Observations for the search: a move back over a standing handover reached its letter, and a complete count with
  // mail in it.
  val handoverBackSeen: bool = wb.hpos > 0 and wb.endAt >= 0 and wb.word.given and wb.fp > wb.endAt
  val countedSeen: bool = wb.word.counted != Set() and wb.fp > wb.endAt
}

// The search of module wayAWayBack: any order of messages, handovers, sign-ins, other sessions' moves back, a lagging
// fan-out, reads and one move back with its count, up to 13 log entries.
module wayAWayBackSim {
  import wayAWayBack.*
  action init = binit
  action step = any {
    all { wb.last < 13, any {
      nondet n = BS.oneOf() bmsg(n),
      nondet s = BS.oneOf() nondet h = BS.oneOf() bhand(s, h),
      nondet s = BS.oneOf() bsignin(s),
      nondet s = BS.oneOf() bbackOther(s),
      bend,
    } },
    nondet x = BS.oneOf() btoolRead(x),
    bfan1, bfanStop, bfanUp,
    nondet y = BS.oneOf() bread(y),
    nondet c = Set(true, false).oneOf() bask(c),
    bold,
    wb' = wb,
  }
}

module wayAWayBackRuns {
  import wayAWayBack.*

  // X goes back: the tool's reading, the end, the count (the read service up or down) and the old side.
  action backWith(x: str, can: bool): bool = btoolRead(x).then(bend).then(bask(can)).then(boldAll)

  // INFRA-8632's first order: A has unread messages 4 and 5 and crashes; X takes it by the handover at 6 and goes back
  // before it has read them.
  action unreadThenHand: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "X"))
  run unreadCountedCaseTest =
    unreadThenHand.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4, 5))
  run unreadUncountedCaseTest = unreadThenHand.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)
  // X reads message 4 before it goes back: only 5 is left to count.
  run readBeforeCaseTest = unreadThenHand.then(bread("A")).then(backWith("X", true))
    .expect(WayBackHolds and wb.word.counted == Set(5) and wb.dlv == Set((4, "X")))
  // X replaced nobody and was never replaced: it passes at once, with no letter.
  run nobodyReplacedCaseTest = binit.then(bmsg("A")).then(backWith("X", false))
    .expect(WayBackHolds and wb.word.given and not(wb.word.coverAll) and wb.word.counted == Set())
  // Fault "no-word-uncounted": the read service gives no answer, and X hears nothing of 4 and 5.
  run noWordUncountedTest = unreadThenHand.then(backWith("X", false)).expect(not(WordCovers))
  // Fault "no-word": no letter at all.
  run noWordTest = unreadThenHand.then(backWith("X", true)).expect(not(WordCovers))

  // INFRA-8632's second order, which is INFRA-8537's second case: A leads to X from 4; X is busy, and messages 5 and 6
  // for A lie unread in X's mailbox; A is opened again at 7; X goes back.
  action openedAgain: bool = binit.then(bhand("A", "X")).then(bmsg("A")).then(bmsg("A")).then(bsignin("A"))
  run openedCountedCaseTest = openedAgain.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5, 6))
  run openedUncountedCaseTest = openedAgain.then(backWith("X", false)).expect(WayBackHolds and wb.word.coverAll)
  // Fault "uncounted-leads-only": without a count, the letter names only the sessions that lead to X now; A no longer
  // does.
  run uncountedLeadsOnlyTest = openedAgain.then(backWith("X", false)).expect(not(WordCovers))

  // INFRA-8537's first case: A leads to B (4), message 5 for A lands in B's mailbox, then B leads to X (6), and X goes
  // back. The copy lies in B's mailbox under A's name.
  action throughB: bool = binit.then(bhand("A", "B")).then(bmsg("A")).then(bhand("B", "X"))
  run throughBCaseTest = throughB.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(5))
  // Faults "count-own-mailbox" (A's mail looked for in A's mailbox only) and "count-own-name" (X's own mail alone).
  run countOwnMailboxTest = throughB.then(backWith("X", true)).expect(not(WordCovers))
  run countOwnNameTest = throughB.then(backWith("X", true)).expect(not(WordCovers))
  // Message 4 for A lies in A's own mailbox; then A leads to B (5) and B to X (6): X reads A's mailbox through the
  // older link A to B.
  action olderLink: bool = binit.then(bmsg("A")).then(bhand("A", "B")).then(bhand("B", "X"))
  run olderLinkCaseTest = olderLink.then(backWith("X", true)).expect(WayBackHolds and wb.word.counted == Set(4))
  // Fault "count-direct-only": the count leaves out A's mailbox.
  run countDirectOnlyTest = olderLink.then(backWith("X", true)).expect(not(WordCovers))

  // After the end: A leads to X (4), X goes back (end at 5), and message 6 for A lies in A's own mailbox.
  action afterEnd: bool = binit.then(bhand("A", "X")).then(backWith("X", true)).then(bmsg("A"))
  run afterEndCaseTest = afterEnd.expect(WayBackHolds and AfterEndOwn and holders(6) == Set("A"))
  // Faults "after-end-to-h" and "after-end-nobody": message 6 goes into X's mailbox, or into none.
  run afterEndToHTest = afterEnd.expect(not(AfterEndOwn))
  run afterEndNobodyTest = afterEnd.expect(not(AfterEndOwn))
  // The chain A, B, X (handovers at 4 and 5), X goes back (end at 6): message 7 for A lies in A's own mailbox and 8 for
  // B in B's; A signs in again at 9 and finds 7.
  action chainAfterEnd: bool =
    binit.then(bhand("A", "B")).then(bhand("B", "X")).then(backWith("X", true)).then(bmsg("A")).then(bmsg("B"))
  run afterEndChainCaseTest = chainAfterEnd.then(bsignin("A"))
    .expect(WayBackHolds and holders(7) == Set("A") and holders(8) == Set("B") and unreadIn("A").contains(7))
  // B signs in instead of A, reads A's mailbox because A's entry leads to B, and gets 7.
  run bSignsInCaseTest = chainAfterEnd.then(bsignin("B")).then(bread("A")).then(bread("B"))
    .expect(WayBackHolds and wb.dlv == Set((7, "B"), (8, "B")))
  // Fault "link-before-dead": 7 lies in B's mailbox; A signs in at 9 and does not find it, and nobody reads B's mailbox.
  run linkBeforeDeadTest = chainAfterEnd.then(bsignin("A"))
    .expect(not(AfterEndOwn) and not(AfterEndReachable) and holders(7) == Set("B"))
  // The second dead end: B is replaced by X (4); A's handover to B (5) is written while B's list does not stand, so it
  // leads to B's older handover; message 6 for A lies in A's own mailbox. Then B starts and reads it, or A does.
  action olderDead: bool = binit.then(bhand("B", "X")).then(bhandNoList("A", "B")).then(bmsg("A"))
  run olderDeadBStartsCaseTest = olderDead.then(bsignin("B")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "B")))
  run olderDeadAStartsCaseTest = olderDead.then(bsignin("A")).then(bread("A"))
    .expect(holders(6) == Set("A") and wb.dlv == Set((6, "A")))

  // Draft v16's first order: A has read message 4; A leads to B (5); message 6 for A goes to B, which reads it; A signs
  // in over the handover (7); message 8 for A is unread when A goes back. The old side begins at 7, not at 5.
  action signinOrder: bool = binit.then(bmsg("A")).then(bread("A")).then(bhand("A", "B")).then(bmsg("A"))
    .then(bread("B")).then(bsignin("A")).then(bmsg("A")).then(backWith("A", true))
  run signinCaseTest =
    signinOrder.expect(WayBackHolds and wb.ostart == 7 and wb.dlv == Set((4, "A"), (6, "B"), (8, "A")))
  // Fault "old-from-receipt": the old side begins at 5 and serves 6 to A, which B had.
  run oldFromReceiptTest = signinOrder.expect(not(NoTwoAgents))

  // Draft v16's second order: A leads to B (4); A goes back while the handover stands, with the read service down at
  // first; message 5 for A goes to B, which reads it; the end lands at 6; message 7 is the old side's.
  action standsOrder: bool = binit.then(bhand("A", "B")).then(btoolRead("A")).then(bask(false)).then(bmsg("A"))
    .then(bread("B")).then(boldAll).then(bend).then(bmsg("A")).then(boldAll)
  run handoverStandsCaseTest = standsOrder
    .expect(WayBackHolds and wb.dlv == Set((5, "B"), (7, "A")) and wb.word.wentTo == "B" and wb.word.since == 4)
  // Fault "old-before-end": the old side serves from 5 before the end stands, and A gets 5, which B had.
  run oldBeforeEndTest = standsOrder.expect(not(NoTwoAgents))
  // The same while B is back (5) at the reading and moves over again (6): message 7 for A goes to B again.
  action movedOverAgain: bool = binit.then(bhand("A", "B")).then(bbackOther("B")).then(btoolRead("A")).then(bask(false))
    .then(bsignin("B")).then(bmsg("A")).then(bread("B")).then(boldAll).then(bend).then(boldAll)
  run movedOverAgainCaseTest = movedOverAgain.expect(WayBackHolds and wb.dlv == Set((7, "B")))
  // Fault "wait-if-leads": the handover led nowhere at the reading, so the old side did not wait, and A gets 7 too.
  run waitIfLeadsTest = movedOverAgain.expect(not(NoTwoAgents))

  // INFRA-8632's order of f0424601: A has unread messages 4 and 5 and crashes; B takes it at 6 and reads none; A goes
  // back and its end lands at 7 over the handover. Nobody reads A's mailbox after that: the count takes 4 and 5, and the
  // letter says that A's mail went to B since 6.
  action ownBeforeHandover: bool = binit.then(bmsg("A")).then(bmsg("A")).then(bhand("A", "B")).then(backWith("A", true))
  run ownBeforeHandoverCaseTest = ownBeforeHandover.expect(WayBackHolds and wb.word.counted == Set(4, 5)
    and wb.word.wentTo == "B" and wb.word.since == 6 and reader("A") == "")
  // Faults "own-before-signin" (v16's count: A never signed in over the handover) and "no-went-to".
  run ownBeforeSigninTest = ownBeforeHandover.expect(not(WordCovers))
  run noWentToTest = ownBeforeHandover.expect(not(WordCovers))
  // X has unread message 4; B takes it over (5) and reads none; X signs in again (6) and goes back before reading 4.
  // The old side begins at 6, so the count takes 4.
  action ownBeforeSignin: bool = binit.then(bmsg("X")).then(bhand("X", "B")).then(bsignin("X")).then(backWith("X", true))
  run ownBeforeSigninCaseTest = ownBeforeSignin.expect(WayBackHolds and wb.ostart == 6 and wb.word.counted == Set(4))
  // Fault "count-others-only": 4 is left out.
  run countOthersOnlyTest = ownBeforeSignin.expect(not(WordCovers))

  // The count's own path: fan-out stops after the handover A to X (4), so message 5 for A is not yet copied when X goes
  // back (end at 6). The first answer is "not known yet"; once fan-out has passed the end the count takes 5; if it has
  // not by the last ask, the letter says "there may be".
  action lagAsk: bool =
    binit.then(bhand("A", "X")).then(bfanStop).then(bmsg("A")).then(btoolRead("X")).then(bend).then(bask(true))
  run countNotKnownCaseTest = lagAsk.then(bfanAll).then(bask(true)).then(boldAll)
    .expect(WayBackHolds and wb.asks == 2 and wb.word.counted == Set(5))
  run countStillNotKnownCaseTest = lagAsk.then(bask(true)).then(bask(true)).then(bask(true)).then(bask(true))
    .then(bask(true)).then(bask(true)).then(bfanAll).expect(WayBackHolds and wb.word.coverAll)
  // Fault "count-before-passed": the first count is taken as complete, and 5 lands after it.
  run countBeforePassedTest = lagAsk.then(bfanAll).expect(not(WordCovers))

  // The old side serves the mover's name alone: A leads to X (4), X goes back (end 5); message 6 for A lies in A's
  // mailbox; A signs in again (7) and reads it.
  action otherNames: bool = afterEnd.then(boldAll).then(bsignin("A")).then(bread("A"))
  run oldOwnNameCaseTest = otherNames.expect(WayBackHolds and wb.dlv == Set((6, "A")))
  // Fault "old-other-names": X gets 6 by the old side, and A from its mailbox.
  run oldOtherNamesTest = otherNames.expect(not(NoTwoAgents))
}

// The both-open check (INFRA-6722's 2c9edc60 and b3726889, INFRA-7180's case ee72350d) on the read side of draft v21,
// lines 218-220 (docs/session-mail-draft-v21.md). Sessions A, B and C. Profile "chain": A was replaced by B (handover
// at 4) and B by C (at 5), and C runs. Profile "older", the second dead end: B was replaced by C (4), and A's handover
// to B (5) was written while B's list did not stand, so it leads to an older handover. From there any order, up to
// APPEND more log entries: a message for A and one for B; sign-ins (a start, an opening again, a move over again); a
// move back of B or C; an end of A's or B's program; C taking B back after the five minutes, or B taking A again;
// fan-out's copies, which may lag; each reader's fetch, hand to its host, receipt and drop; and "finished".
// A message goes into the mailbox at the end of its chain as the log stands at its place; where the chain leads
// nowhere (a session back on the old path, or a handover older than the one before it), into the mailbox of the session
// that it names (3b9fd4c2). A mailbox is read by the session at the end of its chain while that one runs with its list
// standing. A replaced session's mailbox is read from the higher of the others' number and its own place, so a
// confirmed copy is passed over; the named session shows a confirmed copy of its own mailbox as a card. The former
// reader moves no number; its library drops what it has not given to the host, and what the host has open goes on
// (point 10's case). A replaced session's mailbox is finished for its reader once fan-out has passed the newest of the
// handovers on the way and the reader's last sign-in, and all before it is confirmed; then nobody asks for it.
// Faults: "handover-only" (the named session reads its own mailbox only up to its handover), "finished-kept" (a sign-in
// leaves "finished" as it was), "later-link-ignored" (only the replaced session's own handover and the reader's last
// sign-in count, not a later link) and "link-before-dead".
module wayAOpenBoth {
  import waFault.*
  type OEnt = { kind: str, sess: str, to: str, num: int }
  // A copy: the session that the message names, the mailbox it lies in, and whether the chain led nowhere.
  type OCopy = { name: str, box: str, dead: bool }
  // The session records: the names that each one holds, whether it is closed, and the open looks (taker, taken).
  // `marks`: for each record, the names in it that came only along with a try that ended "out" and was answered so
  // (INFRA-7180's 72ba57cc); P1's check alone reads them. `own`: the names that each record holds by a try of its own.
  type ORec = { names: str -> Set[str], closed: str -> bool, looks: Set[(str, str)], marks: str -> Set[str],
    own: str -> Set[str] }
  type OB = {
    log: int -> OEnt, last: int, base: int,
    fp: int,                                      // fan-out has copied the log up to here
    live: str -> bool,                            // the session's program runs
    copies: int -> OCopy,                         // by the message's place
    lib: Set[(int, str)], open: Set[(int, str)], done: Set[(int, str)], // (message, reader)
    conf: Set[int],                               // the mailbox's record has passed the copy
    dlv: Set[(int, str, str)],                    // (message, agent, "turn" or "card")
    told: Set[int],                               // somebody was told of the message
    words: Set[(str, int, int)],                  // a sign-in's word: (session, its handover's place, the sign-in's)
    openAtChange: Set[(int, str)],                // the reader held it open when it stopped being the reader
    lateTurn: Set[(int, str)],                    // a turn on a copy that another had confirmed, outside that case
    finAt: (str, str) -> int,                     // (reader, mailbox): the newest place at which it was finished
    prof: str,                                    // the profile; it gates the ways into an older handover
    rec: ORec,
    procSt: (str, str) -> str, procRead: (str, str) -> int, // the service's takeover of s by t, in steps
    ren: str -> int,                              // a renewal of s's last entry in flight: the entry it read
    recAt: int -> ORec,                           // the records as they stood when the log ended at that place
    restored: bool,
    cut: int,                                     // the log's end after a loss of its newest part (0: none)
    tail: int -> OEnt,                            // the entries that that loss took, by their old place
    // The look versions, by (holder, name): each write of a look gives it a new one (INFRA-8632's d09f82db).
    lookVer: (str, str) -> int,
    procVer: (str, str) -> int,                   // the version of its look that the takeover read
    procPre: (str, str) -> bool,                  // at the note: the holder's last entry was a list (fault F2)
    procVia: (str, str) -> bool,                  // the attempt came from a retry or a pass
    retryHands: Set[int],                         // handovers written by such an attempt
    mv: int -> (str, str, str, int),              // replica r's move under way: (holder, new holder, name, version)
    notices: Set[(str, str, str, bool)],          // pass-moves-held: (asker, name, where it led, whether that one ran)
    took: Set[str],                               // names whose mail a handover took from a live session (P3)
    procAt: (str, str) -> int,                    // pass-moves-held: the log's end when the try read where s leads
    procSnap: (str, str) -> (Set[str], bool),     // t's record as that read found it, for the name's going out
    limit: Set[(str, str)],                       // (session, name): a take that P3's exception allows (case i)
    pend: Set[(str, str)],                        // its notice, which the session gets with its next receipt or heartbeat
    badRead: Set[(int, str)],                     // a page handed to a session that was neither the mailbox's own nor its chain's live end, as judged
    badWrite: Set[(str, str)],                    // (writer, name): an entry for a held name, written with no look of its own, away from the chain's end
    pages: Set[(int, str)],                       // a page that the service has judged for the session and not handed yet
    resigned: Set[(str, str, int)],               // (B, former reader C, place p of B's sign-in): a look for B owed from then on
  }
  var o: OB

  // D is the fourth session of the profile "pmhD" (INFRA-6722's cases e and f); elsewhere it never runs and has no entry.
  pure val OS = Set("A", "B", "C", "D")
  // At most this many log entries after the start: INFRA-7180's case needs five. With six, a complete run still had a
  // growing queue at depth 11 after two minutes, and was stopped (out/wa-openboth-tlc-base-append6-stopped.txt).
  pure val APPEND = 5
  pure val NOENT: OEnt = { kind: "none", sess: "", to: "", num: 0 }
  pure def omax(a: int, b: int): int = if (a > b) a else b
  pure def lastOf(x: OB, s: str, q: int): int =
    1.to(q - 1).fold(0, (a, p) => if (p > a and x.log.get(p).sess == s and x.log.get(p).kind != "msg") p else a)
  pure def kindAt(x: OB, e: int): str = if (e == 0) "none" else x.log.get(e).kind
  pure def numAt(x: OB, e: int): int = if (e == 0) 0 else x.log.get(e).num
  pure def toAt(x: OB, e: int, n: str): str = if (kindAt(x, e) == "hand") x.log.get(e).to else n
  // A link from entry e to its target's entry f leads nowhere where f is an end by a move, or a handover older than e.
  pure def deadLink(x: OB, e: int, f: int): bool =
    kindAt(x, f) == "mend" or (kindAt(x, f) == "hand" and numAt(x, f) < numAt(x, e))
  pure def deadBox(n: str, prev: str): str = if (FAULT == "link-before-dead") prev else n
  // n's chain as the log stands below place q: the mailbox of a message of n there ("old": n is back on the old path,
  // the listener's), the session at its end ("" where it leads nowhere), the newest handover on the way, and n's own.
  // Four sessions make at most three links.
  type OWalk = { box: str, end: str, dead: bool, hands: int, own: int }
  pure def walk(x: OB, n: str, q: int): OWalk =
    val e0 = lastOf(x, n, q)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, q)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, q)
    val t3 = toAt(x, e2, t2)
    val e3 = lastOf(x, t3, q)
    val h2 = omax(e0, e1)
    val h3 = omax(h2, e2)
    if (kindAt(x, e0) == "mend") { box: "old", end: "", dead: false, hands: 0, own: 0 }
    else if (kindAt(x, e0) != "hand") { box: n, end: n, dead: false, hands: 0, own: 0 }
    else if (deadLink(x, e0, e1)) { box: deadBox(n, n), end: "", dead: true, hands: e0, own: e0 }
    else if (kindAt(x, e1) != "hand") { box: t1, end: t1, dead: false, hands: e0, own: e0 }
    else if (deadLink(x, e1, e2)) { box: deadBox(n, t1), end: "", dead: true, hands: h2, own: e0 }
    else if (kindAt(x, e2) != "hand") { box: t2, end: t2, dead: false, hands: h2, own: e0 }
    else if (deadLink(x, e2, e3)) { box: deadBox(n, t2), end: "", dead: true, hands: h3, own: e0 }
    else if (kindAt(x, e3) != "hand") { box: t3, end: t3, dead: false, hands: h3, own: e0 }
    else { box: n, end: "", dead: true, hands: h3, own: e0 }
  // n's chain meets an end by a move: n, or a session on its way, is back on the old path.
  pure def viaMend(x: OB, n: str): bool =
    val e0 = lastOf(x, n, x.last + 1)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, x.last + 1)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, x.last + 1)
    val e3 = lastOf(x, toAt(x, e2, t2), x.last + 1)
    Set(e0, e1, e2, e3).exists(e => kindAt(x, e) == "mend")
  pure def isReader(x: OB, s: str): bool =
    OS.contains(s) and x.live.get(s) and kindAt(x, lastOf(x, s, x.last + 1)) == "list"
  // Who reads mailbox y now ("" for nobody): the session at the end of its chain, if its own record names y
  // (INFRA-8632's 1a50d980: the read service does it so).
  pure def readerOf(x: OB, y: str): str =
    val e = walk(x, y, x.last + 1).end
    if (isReader(x, e) and (e == y or x.rec.names.get(e).contains(y))) e else ""
  // A sign-in is a list at its first writing; a renewal keeps the number of the first writing.
  pure def signinOf(x: OB, r: str): int = 1.to(x.last).fold(0, (a, p) =>
    if (p > a and x.log.get(p).sess == r and x.log.get(p).kind == "list" and x.log.get(p).num == p) p else a)
  // v21's newest place for mailbox y and its reader r.
  pure def newest(x: OB, y: str, r: str): int =
    val w = walk(x, y, x.last + 1)
    val signin = signinOf(x, r)
    if (FAULT == "finished-kept") w.hands
    else if (FAULT == "later-link-ignored") omax(w.own, signin)
    else omax(w.hands, signin)
  pure def finished(x: OB, r: str, y: str): bool = x.finAt.get((r, y)) == newest(x, y, r)
  pure def handOf(x: OB, r: str): int =
    1.to(x.last).fold(0, (a, h) => if (h > a and x.log.get(h).kind == "hand" and x.log.get(h).sess == r) h else a)
  pure def ownReach(x: OB, r: str, p: int): bool = FAULT != "handover-only" or handOf(x, r) == 0 or p <= handOf(x, r)
  pure def held(x: OB, p: int): bool = OS.exists(r => x.lib.contains((p, r)) or x.open.contains((p, r)))
  pure def handledBy(x: OB, p: int, r: str): bool =
    x.lib.contains((p, r)) or x.open.contains((p, r)) or x.done.contains((p, r))
  // The service hands r a page of message p's mailbox: r is at the end of that mailbox's chain and its record names the
  // mailbox (`readerOf`). Fault P2A "read-named-mail" also hands r every copy whose name r's record holds, whatever the
  // chain; fault P2B "judge-by-names" judges by the record's names alone.
  pure def judged(x: OB, r: str, p: int): bool =
    val c = x.copies.get(p)
    if (FAULT == "read-named-mail") readerOf(x, c.box) == r or (isReader(x, r) and x.rec.names.get(r).contains(c.name))
    else if (FAULT == "judge-by-names") isReader(x, r) and (r == c.box or x.rec.names.get(r).contains(c.box))
    else readerOf(x, c.box) == r
  // P2's reader of a page: the mailbox's own session, or the live session at which the mailbox's chain ends.
  pure def rightReader(x: OB, r: str, p: int): bool =
    val b = x.copies.get(p).box
    r == b or (x.live.get(r) and walk(x, b, x.last + 1).end == r)
  // r may take the copy of message p now.
  pure def canRead(x: OB, r: str, p: int): bool =
    val c = x.copies.get(p)
    and {
      c.box != "old", r != "", judged(x, r, p), not(handledBy(x, p, r)),
      if (c.box == r) ownReach(x, r, p) else (not(finished(x, r, c.box)) and not(x.conf.contains(p))),
    }
  pure def reached(x: OB, p: int): bool = OS.exists(a => x.dlv.contains((p, a, "turn")))
  // Who is to get the message now: for a copy that came while its chain led nowhere, the next one who asks for the
  // named session's mail (the session at the end of its chain now); else the reader of its mailbox.
  pure def target(x: OB, p: int): str =
    val c = x.copies.get(p)
    if (c.box == "old") "" else if (c.dead) readerOf(x, c.name) else readerOf(x, c.box)
  // The word to a session that signs in over a handover (draft v138, INFRA-7180's b862f0de) covers each message
  // stored from that handover until the sign-in, for that session or for a session whose mail led through it as the
  // log stood at the message, also where fan-out copies it later. Fault Z16 covers the session's own name alone;
  // fault Z17 only the copies that stood at the sign-in (`told`).
  pure def ledThrough(x: OB, n: str, s: str, q: int): bool =
    val e0 = lastOf(x, n, q)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, q)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, q)
    kindAt(x, e0) == "hand" and (t1 == s or (kindAt(x, e1) == "hand" and (t2 == s
      or (kindAt(x, e2) == "hand" and toAt(x, e2, t2) == s))))
  // Faults Z11 and Z12 leave the word at the sign-in out too: it alone tells A what either fault leaves stranded.
  pure val WORDLESS = Set("word-copies-at-signin", "link-before-dead", "handover-only")
  pure def toldOf(x: OB, p: int): bool =
    val n = x.copies.get(p).name
    x.told.contains(p) or (not(WORDLESS.contains(FAULT)) and x.words.exists(w => w._2 < p and p < w._3
      and (n == w._1 or (FAULT != "word-own-only" and ledThrough(x, n, w._1, p)))))
  pure def stranded(x: OB, p: int): bool = and {
    target(x, p) != "", not(reached(x, p)), not(held(x, p)), not(toldOf(x, p)), not(canRead(x, target(x, p), p)),
  }
  // After each change of the log or of a program: the readers that held a copy open when they stopped being its reader.
  pure def changed(x: OB, y: OB): OB = { ...y, openAtChange: y.openAtChange.union(x.lib.union(x.open).filter(t =>
    readerOf(x, x.copies.get(t._1).box) == t._2 and readerOf(y, y.copies.get(t._1).box) != t._2)) }
  pure def appended(x: OB, e: OEnt): OB = { ...x, log: x.log.put(x.last + 1, { ...e, num: x.last + 1 }), last: x.last + 1 }
  pure def roomFor(x: OB): bool = x.last < x.base + APPEND
  // The entries of a kind that were written first after the start (not renewals).
  pure def countOf(x: OB, k: str, s: str): int = (x.base + 1).to(x.last)
    .filter(p => x.log.get(p).kind == k and x.log.get(p).sess == s and x.log.get(p).num == p).size()
  pure def lst(s: str): OEnt = { kind: "list", sess: s, to: "", num: 0 }
  pure def hnd(s: str, t: str): OEnt = { kind: "hand", sess: s, to: t, num: 0 }
  pure val PAIRS = Set(("B", "A"), ("C", "B"))
  // In "pmhD" D also takes C (INFRA-6722's case f) and asks for B (case h2), and C asks for A (cases g and h).
  // "pmhDC" is "pmhD" where C may also sign in again (VP3's "the session at the end of the chain runs again").
  pure def heldD(x: OB): bool = Set("pmhD", "pmhDC").contains(x.prof)
  pure def pairsOf(x: OB): Set[(str, str)] =
    if (heldD(x)) Set(("B", "A"), ("C", "B"), ("D", "C"), ("C", "A"), ("D", "B")) else PAIRS
  pure def splitOn(x: OB): bool = Set("wayC", "wayRetry", "wayAll", "pm", "pmD", "pmh", "pmhD", "pmhDC").contains(x.prof)
  // The variant "pass-moves" (INFRA-8632's 153a7916 and d09f82db, chosen in INFRA-6722's dccb5f12; draft v40 to v50,
  // point 11, "How it is written"): a look is done only once the chain leads to its holder, read after the handover's
  // write; the pass of each minute moves on a look whose holder was replaced; a look is deleted only on the condition
  // of the version that was read; a sign-in over a handover notes an open look for the former reader (v47, "When it is
  // gone again"). Profile "pmD" also lets B sign in again (case d).
  pure def varOn(x: OB): bool = Set("pm", "pmD", "pmh", "pmhD", "pmhDC").contains(x.prof)
  // The variant "pass-moves-held" (INFRA-8632's condition in full, 1a50d980, with INFRA-6722's 7f1c356f and 241eda43):
  // after the note the service reads the asking session's record, and then where the name leads; if it leads to
  // another session, live or gone, nothing is written; if the record names that session too, the name and its look
  // stay until the look for that session is done; else the name goes out on the condition that the record has not
  // changed since it was read, the look is done, and the asker is told where the mail went (tHeld, tOut). The look is
  // done once the name leads to a session. Profile "pmhD" adds D, C's and D's ends, B's sign-ins, C's asks for A, D's
  // for B, and a second start from A replaced by B and B by C (cases e and f in fewer entries).
  pure def heldOn(x: OB): bool = Set("pmh", "pmhD", "pmhDC").contains(x.prof)
  pure val NOMV = ("", "", "", 0)
  pure def addLook(x: OB, k: (str, str)): OB =
    { ...x, rec: { ...x.rec, looks: x.rec.looks.union(Set(k)) }, lookVer: x.lookVer.set(k, x.lookVer.get(k) + 1) }
  // Fault F8 "unversioned-delete" deletes without the condition.
  pure def delLook(x: OB, k: (str, str), v: int): OB =
    if (FAULT == "unversioned-delete" or x.lookVer.get(k) == v) { ...x, rec: { ...x.rec, looks: x.rec.looks.exclude(Set(k)) } }
    else x
  pure def renewOn(x: OB): bool = Set("wayRenew", "wayAll").contains(x.prof)
  pure def restoreOn(x: OB): bool = Set("wayRestore", "wayAll").contains(x.prof)
  // The records by log place serve only the restore.
  pure def withRec(x: OB, r: ORec): OB = { ...x, rec: r, recAt: if (restoreOn(x)) x.recAt.put(x.last, r) else x.recAt }
  // A record copied into t's: the mark of each name that comes along goes with it, unless t held the name already; a
  // try of t's own for s takes the mark off s.
  pure def noted(r: ORec, t: str, s: str): ORec =
    { ...r, names: r.names.set(t, r.names.get(t).union(Set(s)).union(r.names.get(s))),
      marks: r.marks.set(t, r.marks.get(t).exclude(Set(s)).union(r.marks.get(s).exclude(r.names.get(t)))),
      own: r.own.set(t, r.own.get(t).union(Set(s))) }
  // s's last entry is a handover that leads to an entry older than itself.
  pure def olderAt(x: OB, s: str): bool =
    val e = lastOf(x, s, x.last + 1)
    val f = lastOf(x, toAt(x, e, s), x.last + 1)
    kindAt(x, e) == "hand" and kindAt(x, f) == "hand" and numAt(x, f) < numAt(x, e)
  // A message waits while its session's chain leads nowhere, and a session that runs with its list standing holds that
  // session in its record.
  pure def orphan(x: OB, p: int): bool =
    val c = x.copies.get(p)
    and {
      c.box != "old", not(reached(x, p)), not(toldOf(x, p)), walk(x, c.name, x.last + 1).dead,
      OS.exists(r => isReader(x, r) and x.rec.names.get(r).contains(c.name)),
    }
  pure def procIdle(x: OB): bool = tuples(OS, OS).forall(t => x.procSt.get(t) == "idle") and Set(1, 2).forall(r => x.mv.get(r) == NOMV)
  // A look waits on purpose while the session it is for runs: that session's end is the step that takes it on
  // (INFRA-6722's ac472c9f). In "pass-moves-held" a look also waits while its name leads to a running session that the
  // holder's record names and the holder's look for that one is open: the name and its look stay until that look is
  // done (INFRA-8632's 1a50d980). Every other open look is active.
  pure def waits(x: OB, l: (str, str)): bool =
    val e = walk(x, l._2, x.last + 1).end
    x.live.get(l._2) or (e != "" and e != l._2 and e != l._1 and x.live.get(e) and x.rec.names.get(l._1).contains(e)
      and x.rec.looks.contains((l._1, e)))
  pure def activeLooks(x: OB): Set[(str, str)] = x.rec.looks.filter(l => not(waits(x, l)))
  pure def quiet(x: OB): bool = activeLooks(x) == Set() and procIdle(x)
  pure def replacedName(x: OB, n: str): bool = x.rec.closed.get(n) or kindAt(x, lastOf(x, n, x.last + 1)) == "hand"
  // P1's three places for an unread message: a mailbox that a live session reads, somebody told, or no live session
  // holds the name. VP1 reads the third place as first written ("so the next one who asks gets it"). P1 as decided
  // (INFRA-7180's 72ba57cc, after cc5d553f and INFRA-6722's d10d1520) is VP1R: "or the session at the end of the
  // name's chain is gone, and whoever replaces it gets the mail: the chain ends at the name itself, or at a gone
  // session whose own record names it. No live session holds the name then, but for one to which it came only along
  // with a try that ended "out" and was answered so." VP1S, kept only as an observation, reads the third place as
  // before 72ba57cc and also counts a chain that leads nowhere.
  pure def replacerGets(x: OB, n: str, nowhere: bool): bool =
    val e = walk(x, n, x.last + 1).end
    e == n or (e != "" and not(x.live.get(e)) and x.rec.names.get(e).contains(n)) or (nowhere and e == "")
  pure def gonePlace(x: OB, n: str): bool =
    val e = walk(x, n, x.last + 1).end
    and {
      e != "", not(x.live.get(e)), e == n or x.rec.names.get(e).contains(n),
      not(OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(n) and not(x.rec.marks.get(h).contains(n)))),
    }
  // k: 0 the third place as first written, 1 VP1S, 2 VP1R.
  pure def placedBy(x: OB, p: int, k: int): bool =
    val c = x.copies.get(p)
    val r = readerOf(x, c.box)
    or {
      reached(x, p), toldOf(x, p), held(x, p), r != "" and canRead(x, r, p),
      if (k == 2) gonePlace(x, c.name)
      else not(OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(c.name))) and (k == 0 or replacerGets(x, c.name, true)),
    }
  pure def placed(x: OB, p: int): bool = placedBy(x, p, 0)
  pure def holdsOK(x: OB, s: str): bool =
    OS.forall(r => not(x.live.get(r) and x.rec.names.get(r).contains(s)) or walk(x, s, x.last + 1).end == r)
  // A pass can take the look on now: as an ordinary look of its holder, or (pass-moves) by moving it on.
  pure def passOk(x: OB, t: str, s: str): bool =
    val u = walk(x, t, x.last + 1).end
    or {
      not(x.rec.closed.get(t)) and kindAt(x, lastOf(x, t, x.last + 1)) == "list" and not(x.live.get(s))
        and Set("list", "hand").contains(kindAt(x, lastOf(x, s, x.last + 1))),
      FAULT != "replaced-left-alone" and kindAt(x, lastOf(x, t, x.last + 1)) == "hand" and isReader(x, u),
    }

  pure def ostart(p: str, es: List[OEnt], live: str -> bool, r: ORec): OB = {
    log: 1.to(es.length()).mapBy(q => { ...es[q - 1], num: q }), last: es.length(), base: es.length(),
    fp: es.length(), live: live, copies: Map(), lib: Set(), open: Set(), done: Set(), conf: Set(), dlv: Set(),
    told: Set(), words: Set(), openAtChange: Set(), lateTurn: Set(), finAt: tuples(OS, OS).mapBy(t => -1), prof: p, rec: r,
    procSt: tuples(OS, OS).mapBy(t => "idle"), procRead: tuples(OS, OS).mapBy(t => -1), ren: OS.mapBy(s => -1),
    recAt: Map(es.length() -> r), restored: false, cut: 0, tail: Map(), lookVer: tuples(OS, OS).mapBy(t => 0),
    procVer: tuples(OS, OS).mapBy(t => 0), procPre: tuples(OS, OS).mapBy(t => false),
    procVia: tuples(OS, OS).mapBy(t => false), retryHands: Set(), mv: Map(1 -> NOMV, 2 -> NOMV), notices: Set(),
    took: Set(), procAt: tuples(OS, OS).mapBy(t => 0), procSnap: tuples(OS, OS).mapBy(t => (Set(), false)), limit: Set(),
    pend: Set(), badRead: Set(), badWrite: Set(), pages: Set(), resigned: Set(),
  }
  // A was replaced by B and B by C: B's record holds A, C's holds B and A, and A's and B's are closed. In the second
  // dead end too, since A's handover to B can only stand where A was noted in B's record before C closed it.
  pure val REPLACED: ORec = { names: Map("A" -> Set(), "B" -> Set("A"), "C" -> Set("B", "A"), "D" -> Set()),
    closed: Map("A" -> true, "B" -> true, "C" -> false, "D" -> false), looks: Set(), marks: OS.mapBy(s => Set()),
    own: Map("A" -> Set(), "B" -> Set("A"), "C" -> Set("B"), "D" -> Set()) }
  action oinitWith(older: bool): bool = o' = ostart(if (older) "older" else "chain",
    if (older) [lst("A"), lst("B"), lst("C"), hnd("B", "C"), hnd("A", "B")]
    else [lst("A"), lst("B"), lst("C"), hnd("A", "B"), hnd("B", "C")],
    Map("A" -> false, "B" -> false, "C" -> true, "D" -> false), REPLACED)
  action oinit: bool = nondet older = Set(true, false).oneOf() oinitWith(older)
  // The ways into an older handover start from the three lists, with A gone and B and C running.
  pure val NOREC: ORec = { names: OS.mapBy(s => Set()), closed: OS.mapBy(s => false), looks: Set(), marks: OS.mapBy(s => Set()),
    own: OS.mapBy(s => Set()) }
  action oinitWay(p: str): bool = o' = ostart(p, [lst("A"), lst("B"), lst("C")],
    Map("A" -> false, "B" -> true, "C" -> true, "D" -> false), NOREC)
  // "pmhD" starts from the four lists with A gone (cases d and g), or from A replaced by B and B by C, with C and D
  // running.
  action oinitHeldP(p: str, chain: bool): bool = o' = if (chain)
      ostart(p, [lst("A"), lst("B"), lst("C"), lst("D"), hnd("A", "B"), hnd("B", "C")],
        Map("A" -> false, "B" -> false, "C" -> true, "D" -> true), REPLACED)
    else ostart(p, [lst("A"), lst("B"), lst("C"), lst("D")],
      Map("A" -> false, "B" -> true, "C" -> true, "D" -> true), NOREC)
  action oinitHeld(chain: bool): bool = oinitHeldP("pmhD", chain)
  action oinitHeldD: bool = nondet chain = Set(true, false).oneOf() oinitHeld(chain)
  // A message for A or for B, at most one each.
  action omsg(n: str): bool = all {
    roomFor(o), n != "C", n != "D", 1.to(o.last).forall(p => not(o.log.get(p).kind == "msg" and o.log.get(p).sess == n)),
    o' = appended(o, { kind: "msg", sess: n, to: "", num: 0 }),
  }
  // A sign-in: a program starts or is opened again, or a session on the old path moves over again. It writes the
  // session's own list, also over a handover; over a handover the session is told where its mail went meanwhile, and
  // in the variants an open look is noted for the former reader, the session at the end of its chain (v47, point 11).
  // B signs in at most twice (INFRA-7180's case), A and C once (C twice in "pmhDC"), D never.
  action osignin(s: str): bool =
    val over = kindAt(o, lastOf(o, s, o.last + 1)) == "hand"
    val f = walk(o, s, o.last + 1).end
    val y0 = appended({ ...o, live: o.live.set(s, true) }, lst(s))
    val y = if (varOn(o) and over and f != "" and f != s) addLook(y0, (f, s)) else y0
    val went = y.copies.keys().filter(p => y.copies.get(p).name == s and not(y.copies.get(p).dead) and y.copies.get(p).box != s)
    all {
      roomFor(o), s != "D", countOf(o, "list", s) < (if (s == "B" or (s == "C" and o.prof == "pmhDC")) 2 else 1),
      not(o.live.get(s)) or kindAt(o, lastOf(o, s, o.last + 1)) == "mend",
      o' = changed(o, withRec({ ...y, told: if (over) y.told.union(went) else y.told,
        resigned: if (varOn(o) and over and f != "" and f != s) y.resigned.union(Set((s, f, o.last + 1))) else y.resigned,
        words: if (over) y.words.union(Set((s, lastOf(o, s, o.last + 1), o.last + 1))) else y.words },
        { ...y.rec, closed: y.rec.closed.set(s, false) })),
    }
  // A move back to the old path: the end by the move. The unread mail of the mailboxes that the session read does not
  // go back, and its agent is told (the way back's letter, which module wayAWayBack checks).
  action oback(s: str): bool =
    val y = appended(o, { kind: "mend", sess: s, to: "", num: 0 })
    val unread = o.copies.keys().filter(p => readerOf(o, o.copies.get(p).box) == s and not(reached(o, p)))
    all {
      roomFor(o), s != "A", countOf(o, "mend", s) < 1, isReader(o, s),
      o' = changed(o, { ...y, told: y.told.union(unread) }),
    }
  // A's or B's program ends, in "pmhD" also C's and D's. Its library forgets what it holds; what its host has open
  // stays unconfirmed.
  action oend(s: str): bool = all {
    s != "D" or heldD(o), s != "C" or heldD(o), o.live.get(s),
    o' = changed(o, { ...o, live: o.live.set(s, false), lib: o.lib.filter(t => t._2 != s), pages: o.pages.filter(t => t._2 != s) }),
  }
  // t takes s over once s has gone, in one step: C takes B back after the five minutes; in the ways' profiles also B
  // takes A.
  action otake(t: str, s: str): bool = all {
    not(splitOn(o)), roomFor(o), PAIRS.contains((t, s)), countOf(o, "hand", s) < 1,
    (t, s) == ("C", "B") or not(Set("chain", "older").contains(o.prof)),
    not(o.live.get(s)), kindAt(o, lastOf(o, s, o.last + 1)) == "list", isReader(o, t),
    o' = changed(o, withRec({ ...appended(o, hnd(s, t)), badWrite: if (badW(o, t, s)) o.badWrite.union(Set((t, s))) else o.badWrite,
        resigned: o.resigned.filter(r => r._1 != s or not(takenAbove(appended(o, hnd(s, t)), s, r._3))) },
      { ...noted(o.rec, t, s), closed: o.rec.closed.set(s, true) })),
  }
  // The ways into a handover that leads to an older entry (INFRA-6722's question): the takeover in its steps (v21 line
  // 217), a replica going through an open look again, a renewal that keeps its first number, and a restore of the log
  // and of the records from different moments.
  // Step 1: t's own list stands; the service reads s's last entry, sees s gone, notes an open look and closes s's record.
  action tStart(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    val y = addLook(o, (t, s))
    all {
      splitOn(o), pairsOf(o).contains((t, s)), o.procSt.get((t, s)) == "idle", not(o.rec.looks.contains((t, s))),
      not(o.live.get(s)),
      // In the variant B's service may go on after B's program ended (the late look), and a session that signed in
      // again asks for a name whose chain does not lead to it.
      if (varOn(o)) and {
        kindAt(o, lastOf(o, t, o.last + 1)) == "list", Set("list", "hand").contains(kindAt(o, e)),
        walk(o, s, o.last + 1).end != t,
      } else and { isReader(o, t), kindAt(o, e) == "list", countOf(o, "hand", s) < 1 },
      o' = withRec({ ...y, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
          procVia: o.procVia.set((t, s), false), procVer: o.procVer.set((t, s), y.lookVer.get((t, s))) },
        { ...y.rec, closed: o.rec.closed.set(s, true) }),
    }
  // Step 2: the name, with every name of the closed record, goes into t's record; a closed record takes no more names.
  // In the variants the refusal ends the attempt and the look stays.
  action tNote(t: str, s: str): bool =
    val refused = o.rec.closed.get(t) and not(o.rec.names.get(t).contains(s))
    all {
      o.procSt.get((t, s)) == "closed", varOn(o) or not(refused),
      o' = if (refused) { ...o, procSt: o.procSt.set((t, s), "idle") }
        else withRec({ ...o, procSt: o.procSt.set((t, s), "noted"), procPre: if (FAULT == "chain-before-write")
          o.procPre.set((t, s), kindAt(o, lastOf(o, t, o.last + 1)) == "list") else o.procPre }, noted(o.rec, t, s)),
    }
  // "pass-moves-held", before the write (INFRA-8632's 1a50d980): the service reads t's record, and then where the name
  // leads. To t: the look is done. To another session, live or gone: nothing is written; if t's record names that
  // session too, the name and its look stay until t's look for that one is done; else the name is to go out (tOut).
  // Else the write follows, and the log's end is kept for P3's exception. Faults: F9 "write-over-live" writes where the
  // name leads to another live session; F10 "out-whatever" lets the name go out whatever else the record holds; F11
  // "done-while-named" ends the look while the record names that session; F12 "older-left" ends the look where the
  // name leads nowhere by an older handover, and writes nothing.
  action tHeld(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val other = end != "" and end != s and end != t
    val named = o.rec.names.get(t).contains(end) and FAULT != "out-whatever"
    val y = { ...o, procSt: o.procSt.set((t, s), "idle") }
    all {
      heldOn(o), o.procSt.get((t, s)) == "noted",
      o' = if (end == t) delLook(y, (t, s), o.procVer.get((t, s)))
        else if (other and FAULT == "write-over-live" and o.live.get(end))
          { ...o, procSt: o.procSt.set((t, s), "checked"), procAt: o.procAt.set((t, s), o.last) }
        else if (other and named) (if (FAULT == "done-while-named") delLook(y, (t, s), o.procVer.get((t, s))) else y)
        else if (other) { ...o, procSt: o.procSt.set((t, s), "out"),
          procSnap: o.procSnap.set((t, s), (o.rec.names.get(t), o.rec.closed.get(t))) }
        else if (end == "" and FAULT == "older-left") delLook(y, (t, s), o.procVer.get((t, s)))
        else { ...o, procSt: o.procSt.set((t, s), "checked"), procAt: o.procAt.set((t, s), o.last) },
    }
  // The name goes out of t's record on the condition that the record has not changed since it was read; then the look
  // is done, and t is told once where the mail went. Else the attempt ends and the look stays. A name that came only
  // along with s's record gets the mark of P1's check (`marks`); one that t also holds by a try of its own, or that
  // came along with another try of t's that stands, gets none. Fault P1N "out-unanswered" leaves t unanswered, so no
  // mark.
  action tOut(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val same = o.procSnap.get((t, s)) == (o.rec.names.get(t), o.rec.closed.get(t))
    val y = { ...o, procSt: o.procSt.set((t, s), "idle"), procSnap: o.procSnap.set((t, s), (Set(), false)) }
    val left = o.rec.names.get(t).exclude(Set(s))
    val own = o.rec.own.get(t).exclude(Set(s))
    val also = own.union(own.map(m => o.rec.names.get(m)).flatten())
    val mk = if (FAULT == "out-unanswered") o.rec.marks.get(t).exclude(Set(s))
      else o.rec.marks.get(t).exclude(Set(s)).union(o.rec.names.get(s).intersect(left).exclude(also))
    all {
      o.procSt.get((t, s)) == "out",
      o' = if (same) delLook(withRec({ ...y, notices: o.notices.union(Set((t, s, end, end != "" and o.live.get(end)))) },
          { ...o.rec, names: o.rec.names.set(t, left), marks: o.rec.marks.set(t, mk), own: o.rec.own.set(t, own) }),
          (t, s), o.procVer.get((t, s)))
        else y,
    }
  // The notice of P3's exception: r gets it with its next receipt or heartbeat.
  action obeat(r: str, n: str): bool =
    val end = walk(o, n, o.last + 1).end
    all {
      o.pend.contains((r, n)), o.live.get(r),
      o' = { ...o, pend: o.pend.exclude(Set((r, n))), notices: o.notices.union(Set((r, n, end, end != "" and o.live.get(end)))) },
    }
  // Step 3: the handover, on the condition that s's last entry is still the one read. In the draft the look is then
  // done; in the variant step 4 reads the chain first (fault F7 "done-at-write" keeps the draft's step). If the write
  // fails, the look stays open.
  action tWrite(t: str, s: str): bool =
    val ok = lastOf(o, s, o.last + 1) == o.procRead.get((t, s))
    val doneNow = not(varOn(o)) or FAULT == "done-at-write"
    val w0 = { ...appended(o, hnd(s, t)), procSt: o.procSt.set((t, s), if (doneNow) "idle" else "written"),
      retryHands: if (o.procVia.get((t, s))) o.retryHands.union(Set(o.last + 1)) else o.retryHands,
      badWrite: if (badW(o, t, s)) o.badWrite.union(Set((t, s))) else o.badWrite,
      resigned: o.resigned.filter(r => r._1 != s or not(takenAbove(appended(o, hnd(s, t)), s, r._3))) }
    val moved = tookFrom(o, w0)
    // P3's exception (INFRA-6722's 241eda43): the session that the mail is taken from signed in after this try read
    // where the name leads (case i). That session gets a notice.
    val exc = moved.filter(n => heldOn(o) and signinOf(o, walk(o, n, o.last + 1).end) > o.procAt.get((t, s)))
    val told = exc.map(n => (walk(o, n, o.last + 1).end, n))
    val w = { ...w0, took: o.took.union(moved.exclude(exc)), limit: o.limit.union(told), pend: o.pend.union(told),
      procAt: o.procAt.set((t, s), 0) }
    all {
      o.procSt.get((t, s)) == (if (heldOn(o)) "checked" else "noted"), roomFor(o) or not(ok),
      o' = if (ok) changed(o, if (doneNow) withRec(w, { ...o.rec, looks: o.rec.looks.exclude(Set((t, s))) }) else w)
        else { ...o, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0) },
    }
  // Variant step 4 (rule 1): read s's chain at the leader; the look is done only once it leads to t itself. In
  // "pass-moves-held" it is done only once s's newest entry is a handover whose chain leads to a running session, or
  // to a gone session whose own record names s (`takenAbove`, INFRA-7180's 4cf88ee3 and e1a90a4c): s's own running,
  // or its own list as its newest entry, does not end it, and the next pass goes on, for t or for the session at the
  // end of t's chain. There the read at the leader and the delete of the look are two operations, between which a
  // sign-in can note the look again: a look judged done waits in "judged" for `tDelete`, on the version read at the
  // start; one judged not done ends the try at once. Faults F1 "done-anybody" (to anybody, on "pass-moves"), F2
  // "chain-before-write" (the holder's last entry as read at the note) and "own-list-ends-look" (on
  // "pass-moves-held", a chain that ends at any session, s itself too).
  action tCheck(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val done = if (FAULT == "chain-before-write") o.procPre.get((t, s))
      else if (heldOn(o)) (if (FAULT == "own-list-ends-look") end != "" else takenAbove(o, s, 0))
      else if (FAULT == "done-anybody") end != "" else end == t
    val y = { ...o, procSt: o.procSt.set((t, s), "idle") }
    all {
      varOn(o), o.procSt.get((t, s)) == "written",
      o' = if (done and heldOn(o)) { ...o, procSt: o.procSt.set((t, s), "judged") }
        else if (done) delLook(y, (t, s), o.procVer.get((t, s))) else y,
    }
  action tDelete(t: str, s: str): bool = all {
    o.procSt.get((t, s)) == "judged",
    o' = delLook({ ...o, procSt: o.procSt.set((t, s), "idle") }, (t, s), o.procVer.get((t, s))),
  }
  // A replica goes through an open look once a minute: it reads s's last entry again and goes on from step 2.
  action tRetry(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      Set("wayRetry", "wayAll").contains(o.prof), o.rec.looks.contains((t, s)), o.procSt.get((t, s)) == "idle",
      not(o.live.get(s)), kindAt(o, e) == "list",
      o' = { ...o, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
        procVia: o.procVia.set((t, s), true) },
    }
  // The service stops in the middle of a takeover; its open look stays.
  action tStop(t: str, s: str): bool = all {
    varOn(o) or Set("wayRetry", "wayAll").contains(o.prof), o.procSt.get((t, s)) != "idle",
    o' = { ...o, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0),
      procSnap: o.procSnap.set((t, s), (Set(), false)) },
  }
  // Variant: the pass takes an open look of a holder that was not replaced as an ordinary look, from step 2.
  action pStart(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      varOn(o), o.rec.looks.contains((t, s)), o.procSt.get((t, s)) == "idle", not(o.rec.closed.get(t)),
      kindAt(o, lastOf(o, t, o.last + 1)) == "list", not(o.live.get(s)), Set("list", "hand").contains(kindAt(o, e)),
      o' = { ...o, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
        procVia: o.procVia.set((t, s), true), procVer: o.procVer.set((t, s), o.lookVer.get((t, s))) },
    }
  // Variant: replica r moves on a look whose holder was replaced and whose entry leads to a session that runs: it
  // writes the new holder's look, then deletes the old one on the condition of the version it read. Faults F3
  // "replaced-left-alone" (no move) and F4 "delete-before-write" (the other order).
  action pMove1(r: int, t: str, s: str): bool =
    val u = walk(o, t, o.last + 1).end
    val v = o.lookVer.get((t, s))
    val y = if (FAULT == "delete-before-write") delLook(o, (t, s), v) else addLook(o, (u, s))
    all {
      varOn(o), FAULT != "replaced-left-alone", o.mv.get(r) == NOMV, o.rec.looks.contains((t, s)),
      kindAt(o, lastOf(o, t, o.last + 1)) == "hand", isReader(o, u),
      o' = { ...y, mv: o.mv.set(r, (t, u, s, v)) },
    }
  action pMove2(r: int): bool =
    val m = o.mv.get(r)
    val y = if (FAULT == "delete-before-write") addLook(o, (m._2, m._3)) else delLook(o, (m._1, m._3), m._4)
    all { m != NOMV, o' = { ...y, mv: o.mv.set(r, NOMV) } }
  action mStop(r: int): bool = all { o.mv.get(r) != NOMV, o' = { ...o, mv: o.mv.set(r, NOMV) } }
  // A renewal reads s's last entry, a handover whose chain leads to a session that runs, or a list (also once more
  // after the session has gone), and writes it again with the number of its first writing if it is still the last.
  // Fault "renewal-new-number" gives the renewal a new number.
  action renRead(s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      renewOn(o), o.ren.get(s) < 0,
      kindAt(o, e) == "list" or (kindAt(o, e) == "hand" and isReader(o, walk(o, s, o.last + 1).end)),
      o' = { ...o, ren: o.ren.set(s, e) },
    }
  action renWrite(s: str): bool =
    val e = o.ren.get(s)
    val ok = e > 0 and lastOf(o, s, o.last + 1) == e
    val again = if (e <= 0) NOENT else if (FAULT == "renewal-new-number") { ...o.log.get(e), num: o.last + 1 }
      else o.log.get(e)
    all {
      e > 0, roomFor(o) or not(ok),
      o' = if (ok) changed(o, { ...o, log: o.log.put(o.last + 1, again), last: o.last + 1, ren: o.ren.set(s, -1) })
        else { ...o, ren: o.ren.set(s, -1) },
    }
  // A restore of the log to its first k entries, under a new identity whose numbers go on after k, and of the records
  // as they stood when the log ended at j, which may be another moment. Every writer is held, so no step in flight
  // lands after it; an open look in the restored records is gone through again. At most once, before any message.
  action orestore(k: int, j: int): bool = all {
    restoreOn(o), not(o.restored), 1.to(o.last).forall(p => o.log.get(p).kind != "msg"), o.recAt.keys().contains(j),
    3 <= k, k <= o.last,
    o' = changed(o, { ...o, log: 1.to(k).mapBy(p => o.log.get(p)), last: k, fp: if (o.fp < k) o.fp else k,
      rec: o.recAt.get(j), procSt: tuples(OS, OS).mapBy(t => "idle"), procRead: tuples(OS, OS).mapBy(t => -1),
      ren: OS.mapBy(s => -1), restored: true }),
  }
  // A list that the read service writes back from its copy counts from its own new number (spec v108; the library
  // sends it again with first_write). An end or a handover keeps the number of its first writing where that lies at or
  // below the end that the log had after the loss, also under a new identity of the log, and gets its new number
  // otherwise (INFRA-7053's handover point). They go back in the order of their first writings. Fault WB1
  // "writeback-order" writes them back in the other order; WB2 "writeback-keeps-number" keeps every number.
  pure def byFirst(es: List[OEnt]): List[OEnt] =
    range(1, es.foldl(0, (a, e) => omax(a, e.num)) + 1).foldl([], (l, n) => l.concat(es.select(e => e.num == n)))
  pure def writtenBack(x: OB, es: List[OEnt], end: int): OB =
    val order = if (FAULT == "writeback-order") byFirst(es).foldl([], (l, e) => [e].concat(l)) else byFirst(es)
    order.foldl(x, (y, e) => if (FAULT == "writeback-keeps-number" or (e.kind != "list" and e.num <= end))
      { ...y, log: y.log.put(y.last + 1, e), last: y.last + 1 } else appended(y, e))
  // A loss of the whole log (INFRA-8632 3a69b317 case 2, 6dd17956 point 3): the log comes back under a new identity
  // whose numbers go on after the old ones, with the session records standing; the read service writes back each
  // session's newest list-subject entry, as what it was (a list, an end by a move, a handover). The end after the loss
  // is the old last number, so each end and handover keeps its number, and each list takes its new one. Fan-out has
  // copied every message first, and no step is under way (the loss of messages and the service's own races stay out).
  // At most once (`restored`).
  pure def newestOf(x: OB, s: str): int = lastOf(x, s, x.last + 1)
  action ologLoss: bool =
    val es = OS.filter(s => newestOf(o, s) > 0).fold([], (l, s) => l.append(o.log.get(newestOf(o, s))))
    all {
      not(o.restored), o.cut == 0, o.fp == o.last, procIdle(o), o.last + es.length() <= o.base + APPEND,
      o' = changed(o, { ...writtenBack(o, es, o.last), restored: true }),
    }
  // A loss of the log's newest part without a new identity (INFRA-8632 09:03Z; scripted only, outside TLC's step): the
  // log keeps its first k entries and gives the numbers above k again, with the session records standing. Messages
  // may be stored before the read service writes the lost entries back (`owriteBack`). The loss of messages and the
  // service's own races stay out, as above.
  action olose(k: int): bool = all {
    not(o.restored), o.cut == 0, o.fp == o.last, procIdle(o), 3 <= k, k < o.last,
    (k + 1).to(o.last).forall(p => o.log.get(p).kind != "msg"),
    o' = changed(o, { ...o, log: 1.to(k).mapBy(p => o.log.get(p)), last: k, fp: k, cut: k,
      tail: (k + 1).to(o.last).mapBy(p => o.log.get(p)) }),
  }
  // Each session's newest list-subject entry that the loss took, unless the log holds a newer one of it by now.
  action owriteBack: bool =
    val lostOf = OS.filter(s => o.tail.keys().exists(p => o.tail.get(p).sess == s)
      and (o.cut + 1).to(o.last).forall(p => o.log.get(p).sess != s or o.log.get(p).kind == "msg"))
    val es = lostOf.fold([], (l, s) =>
      l.append(o.tail.get(o.tail.keys().filter(p => o.tail.get(p).sess == s).fold(0, (a, p) => omax(a, p)))))
    all {
      o.cut > 0, not(o.restored), procIdle(o), o.last + es.length() <= o.base + APPEND,
      o' = changed(o, { ...writtenBack(o, es, o.cut), restored: true }),
    }
  // Fan-out copies the next entry of the log; a message goes where its chain led at its place.
  action ofan: bool =
    val e = if (o.fp < o.last) o.log.get(o.fp + 1) else NOENT
    val w = walk(o, e.sess, o.fp + 1)
    all {
      o.fp < o.last,
      o' = { ...o, fp: o.fp + 1,
        copies: if (e.kind == "msg") o.copies.put(o.fp + 1, { name: e.sess, box: w.box, dead: w.dead }) else o.copies },
    }
  // P2's writes: a live session t writes an entry for s while it holds s, with no look of its own for s, and s's chain
  // ends elsewhere. A gone session's service writing on a try still under way is no such write (P2 speaks of a live
  // session).
  pure def badW(x: OB, t: str, s: str): bool = x.live.get(t) and x.rec.names.get(t).contains(s)
    and not(x.rec.looks.contains((t, s))) and walk(x, s, x.last + 1).end != t
  // The service hands r a page that it has judged (`olook` then `opage`, or both at once here): a reader's library
  // takes a copy; a confirmed copy of its own mailbox is a card.
  pure def handed(x: OB, r: str, p: int): OB =
    if (x.conf.contains(p)) { ...x, done: x.done.union(Set((p, r))), dlv: x.dlv.union(Set((p, r, "card"))) }
    else { ...x, lib: x.lib.union(Set((p, r))) }
  pure def lookedAt(x: OB, r: str, p: int): OB =
    if (rightReader(x, r, p)) x else { ...x, badRead: x.badRead.union(Set((p, r))) }
  action ofetch(r: str, p: int): bool = all {
    o.copies.keys().contains(p), canRead(o, r, p),
    o' = handed(lookedAt(o, r, p), r, p),
  }
  // INFRA-8632's fbc3ea6d: the service judges the page, and the chain may change before the page is handed; the
  // receipt is judged anew (`orcpt`). A page goes only to the connection that asked: none after its program ended.
  action olook(r: str, p: int): bool = all {
    o.copies.keys().contains(p), canRead(o, r, p), not(o.pages.contains((p, r))),
    o' = { ...lookedAt(o, r, p), pages: o.pages.union(Set((p, r))) },
  }
  action opage(r: str, p: int): bool = all {
    o.pages.contains((p, r)), o.live.get(r), not(handledBy(o, p, r)),
    o' = { ...handed(o, r, p), pages: o.pages.exclude(Set((p, r))) },
  }
  // The library gives the copy to the host, which acts on it: a turn of the agent.
  action ogive(r: str, p: int): bool = all {
    o.lib.contains((p, r)),
    o' = { ...o, lib: o.lib.exclude(Set((p, r))), open: o.open.union(Set((p, r))), dlv: o.dlv.union(Set((p, r, "turn"))),
      lateTurn: if (o.conf.contains(p) and not(o.openAtChange.contains((p, r)))) o.lateTurn.union(Set((p, r)))
        else o.lateTurn },
  }
  // The receipt: it moves the record's number only while its sender reads that mailbox.
  action orcpt(r: str, p: int): bool = all {
    o.open.contains((p, r)), o.live.get(r),
    o' = { ...o, open: o.open.exclude(Set((p, r))), done: o.done.union(Set((p, r))),
      conf: if (readerOf(o, o.copies.get(p).box) == r) o.conf.union(Set(p)) else o.conf },
  }
  // A former reader's library drops what it has not given to the host.
  action odrop(r: str, p: int): bool = all {
    o.lib.contains((p, r)), readerOf(o, o.copies.get(p).box) != r,
    o' = { ...o, lib: o.lib.exclude(Set((p, r))) },
  }
  action ofinish(r: str, y: str): bool =
    val n = newest(o, y, r)
    all {
      y != r, readerOf(o, y) == r, o.fp >= n, o.finAt.get((r, y)) != n,
      o.copies.keys().forall(p => o.copies.get(p).box != y or p >= n or o.conf.contains(p)),
      o' = { ...o, finAt: o.finAt.set((r, y), n) },
    }

  // No message is left where the one who is to get it cannot, unless it reached an agent or somebody was told.
  val NoStranded: bool = o.copies.keys().forall(p => not(stranded(o, p)))
  // Two agents act on a message only in point 10's case: all but one of them held it open at a change of reader.
  val BothOnlyOpen: bool = o.copies.keys().forall(p =>
    OS.filter(a => o.dlv.contains((p, a, "turn")) and not(o.openAtChange.contains((p, a)))).size() <= 1)
  // Where one has confirmed a message, another sees that (a card or nothing), outside that case.
  val ConfirmedShown: bool = o.lateTurn == Set()
  val OpenBothCheck: bool = NoStranded and BothOnlyOpen and ConfirmedShown
  val NamedSessionRule: bool =
    o.copies.keys().forall(p => not(o.copies.get(p).dead) or o.copies.get(p).box == o.copies.get(p).name)
  // Observations of the cases, each the negation of what a complete run is to reach.
  val noBoth: bool = o.copies.keys().forall(p => OS.filter(a => o.dlv.contains((p, a, "turn"))).size() <= 1)
  val noCard: bool = not(o.dlv.exists(d => d._3 == "card"))
  // C finds a message that came while the chain led nowhere, after a later handover of B to C (INFRA-7180's case).
  val noLinkAgain: bool = not(o.copies.keys().exists(p => o.copies.get(p).dead and o.dlv.contains((p, "C", "turn"))
    and (o.base + 1).to(o.last).exists(h => h > p and o.log.get(h).kind == "hand" and o.log.get(h).sess == "B")))
  // C moved over again and found such a message.
  val noOverAgain: bool = not(countOf(o, "mend", "C") == 1 and countOf(o, "list", "C") >= 1
    and o.copies.keys().exists(p => o.copies.get(p).dead and o.dlv.contains((p, "C", "turn"))))
  // In the second dead end, B or A starts and gets the message.
  val noOlderB: bool = not(o.prof == "older" and o.copies.keys().exists(p => o.copies.get(p).dead
    and o.dlv.contains((p, "B", "turn"))))
  val noOlderA: bool = not(o.prof == "older" and o.copies.keys().exists(p => o.copies.get(p).dead
    and o.dlv.contains((p, "A", "turn"))))
  // A handover leads to an entry older than itself (the second dead end).
  val noOlderTarget: bool = not(OS.exists(s => olderAt(o, s)))
  // A message waits while its chain leads nowhere, and a session that runs holds its session by record.
  val noOrphan: bool = not(o.copies.keys().exists(p => orphan(o, p)))
  // Item 1: an older handover written by a retry (or, in the variant, by a pass).
  val noRetryOlder: bool = not(OS.exists(s => olderAt(o, s) and o.retryHands.contains(lastOf(o, s, o.last + 1))))
  val allChecks: bool = OpenBothCheck and NamedSessionRule and noBoth and noCard and noLinkAgain and noOverAgain
    and noOlderB and noOlderA and noOlderTarget and noOrphan
  // The variant's properties. P1 (INFRA-6722) and P2 (INFRA-8632) in quiet states: no look open, no step under way.
  val VP1: bool = not(quiet(o)) or o.copies.keys().forall(p => not(replacedName(o, o.copies.get(p).name)) or placed(o, p))
  val VP2: bool = not(quiet(o)) or OS.forall(s => o.live.get(s) or holdsOK(o, s))
  // P2 as written: only the looks for that name are asked about.
  val VP2Literal: bool = OS.forall(s => o.live.get(s) or o.rec.looks.exists(l => l._2 == s) or holdsOK(o, s))
  // VP3 as INFRA-7180 decided (05:26Z, after INFRA-6722's ac472c9f): "When no step is under way, each open look can
  // be taken on, or its holder's chain ends at a session that is gone; then the look moves on as soon as a running
  // session replaces that session." The chain ends as in P1: an older handover leads nowhere, and a session that is
  // back on the old path ends it.
  pure def holderEndGone(x: OB, h: str): bool =
    val e = walk(x, h, x.last + 1).end
    e == "" or not(x.live.get(e)) or viaMend(x, h)
  val VP3: bool = not(procIdle(o)) or activeLooks(o).forall(l => passOk(o, l._1, l._2) or holderEndGone(o, l._1))
  // The repair behind P2's narrowing (a stopped session's late write is no P2 write; caller, 05:5xZ): when no step is
  // under way, a name whose chain leads nowhere by an older handover has an open look, so whoever replaces the end of
  // its chain writes the name over and reads its mail (lateWriteRepairedCaseTest). A chain that meets a session back
  // on the old path is left out, as in P1. Fault F12 "older-left" ends such a look without the write.
  val LateWriteRepaired: bool = not(quiet(o)) or OS.forall(n => viaMend(o, n) or not(walk(o, n, o.last + 1).dead)
    or o.rec.looks.exists(l => l._2 == n))
  // INFRA-7180's words (the gap that J8 showed): "When B signs in at place p and a former reader C is noted, an open
  // look for B stands from then on, for C or for the session at which C's chain ends. It goes only once a handover of B
  // that stands above p leads to a running session, or once all mail of B has ended by age. B's own running does not
  // end it, and a try that read an older version of the look does not either." `resigned` holds (B, C, p); a handover
  // write that meets the first condition takes it out; the caller's decision (b) widens it to "a handover of B above
  // p leads to a running session, or to a gone session whose own record names B" (P1's third place then gives B's
  // mail to whoever replaces that session). Module wayAOpenBoth has no ageing, so the second never comes.
  pure def takenAbove(x: OB, b: str, p: int): bool =
    val e = lastOf(x, b, x.last + 1)
    val end = walk(x, b, x.last + 1).end
    e > p and kindAt(x, e) == "hand" and end != "" and (x.live.get(end) or x.rec.names.get(end).contains(b))
  val ResignedLookKept: bool = o.resigned.forall(r =>
    o.rec.looks.exists(l => l._2 == r._1 and (l._1 == r._2 or l._1 == walk(o, r._2, o.last + 1).end)))
  // Observations of the cases: (a) an older handover; (b) a handover written by a pass; (c) a look whose holder's
  // record is closed and lacks the name; (d) a move under way whose look got a newer version meanwhile.
  val noPassWrite: bool = o.retryHands == Set()
  val noLateLook: bool = not(o.rec.looks.exists(l => o.rec.closed.get(l._1) and not(o.rec.names.get(l._1).contains(l._2))
    and o.procSt.get(l) == "idle"))
  val noNewLookKept: bool = not(Set(1, 2).exists(r => o.mv.get(r) != NOMV
    and o.rec.looks.contains((o.mv.get(r)._1, o.mv.get(r)._3)) and o.lookVer.get((o.mv.get(r)._1, o.mv.get(r)._3)) > o.mv.get(r)._4))
  val varChecks: bool = VP1 and VP2 and VP2Literal and VP3 and noOlderTarget and noPassWrite and noLateLook
    and noNewLookKept and noRetryOlder
  // P2 as INFRA-7180 decided (INFRA-7053 cfb0c6a1, reading (a)): "When no look is open: nobody reads A's mailbox but A
  // itself and the live session at which A's chain ends. If A's chain ends at a live session, that session holds the
  // name A and reads A's mailbox. A live session that holds the name A and is not at the end of A's chain reads
  // nothing of A, and writes no entry for it." A read is a page handed to a session, judged by the chain when the
  // service judges it (`badRead`, at every moment); a write is judged when it is written (`badWrite`). Left out on
  // purpose as before (INFRA-7180's 7445e0bc): n's chain meets a session back on the old path.
  pure def heldByLive(x: OB, n: str): bool = OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(n))
  pure def selfBack(x: OB, n: str): bool = x.live.get(n) and walk(x, n, x.last + 1).end == n
  pure def endReads(x: OB, n: str): bool =
    val e = walk(x, n, x.last + 1).end
    e == "" or not(x.live.get(e)) or readerOf(x, n) == e
  val VP2R: bool = o.badRead == Set() and o.badWrite == Set()
    and (not(quiet(o)) or OS.forall(n => viaMend(o, n) or endReads(o, n)))
  // P3 (INFRA-8632's 577d8a50, with INFRA-6722's exception, 241eda43): no handover takes a name's mail from the live
  // session at the end of its chain, to another session or to nowhere, unless that session signed in after the service
  // had read where the name leads, for this same write; only a sign-in does that.
  pure def tookName(x: OB, y: OB, n: str): bool =
    val b = walk(x, n, x.last + 1).end
    b != "" and x.live.get(b) and walk(y, n, y.last + 1).end != b
  pure def tookFrom(x: OB, y: OB): Set[str] = OS.filter(n => tookName(x, y, n))
  val NoTakeLive: bool = o.took == Set()
  // Observations of the cases of "pass-moves-held", each the negation of what a run is to reach: (d) B's try finds A
  // leading to live C and stops, or C's finds A at live B; (e) B ends after it took A back, and a later message of A
  // reaches C or D; (f) C→D was written while A's chain ended at B, D holds A, and D gets a message of A; (g) C asked
  // for A while A led to B, gone. And the two states that P2 leaves out, in a quiet state where a live session holds
  // the name.
  val noHeldB: bool = not(o.notices.exists(m => m._1 == "B" and m._2 == "A" and m._4))
  val noHeldC: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "A" and m._4))
  pure def bTookA(x: OB): bool =
    val g = signinOf(x, "B")
    g > x.base and (walk(x, "A", g + 1).end == "B"
      or (g + 1).to(x.last).exists(h => x.log.get(h).kind == "hand" and x.log.get(h).sess == "A" and x.log.get(h).to == "B"))
  val noE: bool = not(bTookA(o) and not(o.live.get("B")) and o.copies.keys().exists(p => o.copies.get(p).name == "A"
    and p > signinOf(o, "B") and (o.dlv.contains((p, "C", "turn")) or o.dlv.contains((p, "D", "turn")))))
  val noF: bool = not(o.rec.names.get("D").contains("A") and (o.base + 1).to(o.last).exists(h =>
      o.log.get(h).kind == "hand" and o.log.get(h).sess == "C" and o.log.get(h).to == "D" and walk(o, "A", h).end == "B")
    and o.copies.keys().exists(p => o.copies.get(p).name == "A" and o.dlv.contains((p, "D", "turn"))))
  val noG: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "A" and not(m._4)))
  val noSelfOut: bool = not(quiet(o) and OS.exists(n => selfBack(o, n)
    and OS.exists(h => h != n and o.live.get(h) and o.rec.names.get(h).contains(n))))
  val noBackOut: bool = not(quiet(o) and OS.exists(n => viaMend(o, n) and heldByLive(o, n)))
  // (h) A's look stays because its holder's record names the gone session to which A leads, and the holder's look for
  // that one is open; (h2) B and A both went out of C's record, to D; (i) a take that P3's exception allows, and its
  // notice given.
  pure def stays(x: OB, l: (str, str)): bool =
    val e = walk(x, l._2, x.last + 1).end
    and {
      x.procSt.get(l) == "idle", e != "", e != l._2, e != l._1, not(x.live.get(e)), x.rec.names.get(l._1).contains(e),
      x.rec.looks.contains((l._1, e)),
    }
  val noHStay: bool = not(o.rec.looks.exists(l => stays(o, l)))
  val noH2: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "B" and m._3 == "D")
    and o.notices.exists(m => m._1 == "C" and m._2 == "A" and m._3 == "D"))
  val noLimit: bool = o.limit == Set()
  val noLimitTold: bool = not(o.limit.exists(l => o.notices.exists(m => m._1 == l._1 and m._2 == l._2)))
  pure def p1With(x: OB, k: int): bool = not(quiet(x)) or x.copies.keys().forall(p =>
    not(replacedName(x, x.copies.get(p).name)) or placedBy(x, p, k))
  val VP1R: bool = p1With(o, 2)
  val VP1S: bool = p1With(o, 1)
  // A quiet state where an unread message counts as placed only because its chain leads nowhere.
  val noNowhereOnly: bool = not(VP1S and not(VP1R))
  val heldChecks: bool = VP1R and VP1 and VP1S and VP2R and VP3 and LateWriteRepaired and ResignedLookKept and NoTakeLive
    and VP2 and noOlderTarget and noPassWrite
    and noLateLook and noNewLookKept and noHeldB and noHeldC and noE and noF and noG and noSelfOut and noBackOut
    and noHStay and noH2 and noLimit and noLimitTold and noNowhereOnly
  action ostep: bool = any {
    nondet n = OS.oneOf()
      if (varOn(o)) any { oend(n), omsg("A"), all { Set("pmD", "pmhD", "pmhDC").contains(o.prof), osignin("B") },
        all { o.prof == "pmhDC", osignin("C") } }
      else any { omsg(n), osignin(n), oback(n), oend(n), renRead(n), renWrite(n) },
    nondet t = OS.oneOf() nondet s = OS.oneOf()
      any { otake(t, s), tStart(t, s), tNote(t, s), tHeld(t, s), tOut(t, s), tWrite(t, s), tRetry(t, s), tStop(t, s),
        tCheck(t, s), tDelete(t, s), pStart(t, s), obeat(t, s), nondet r = Set(1, 2).oneOf() pMove1(r, t, s) },
    nondet r = Set(1, 2).oneOf() any { pMove2(r), mStop(r) },
    nondet k = 3.to(o.last).oneOf() nondet j = 3.to(o.last).oneOf() orestore(k, j),
    ofan,
    nondet r = OS.oneOf() nondet y = OS.oneOf() ofinish(r, y),
    nondet r = OS.oneOf() nondet p = (o.base + 1).to(o.base + APPEND).oneOf()
      any { ofetch(r, p), ogive(r, p), orcpt(r, p), odrop(r, p), olook(r, p), opage(r, p) },
  }
}

// Every order, for the search and for TLC: the two profiles of the both-open check.
module wayAOpenBothSim {
  import wayAOpenBoth.*
  action init = oinit
  action step = ostep
  // Named here so that the TLA+ that Quint compiles keeps each property for TLC's configuration.
  val checks: bool = allChecks
}
// INFRA-6722's ways into an older handover, one profile each: the takeover in steps (c), with the replicas' retries
// too, renewals with one-step takeovers (b), a restore with one-step takeovers (a), and all of them together.
module wayAWayCSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayC")
  action step = ostep
  val checks: bool = allChecks
}
module wayAWayRetrySim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRetry")
  action step = ostep
  val checks: bool = allChecks and noRetryOlder
}
module wayAWayRenewSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRenew")
  action step = ostep
  val checks: bool = allChecks
}
module wayAWayRestoreSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRestore")
  action step = ostep
  val checks: bool = allChecks
}
module wayAWayAllSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayAll")
  action step = ostep
  val checks: bool = allChecks
}
// The variant "pass-moves": cases (a), (b) and (c) with stops and two replicas in "pm"; with B's sign-in in "pmD".
module wayAPmSim {
  import wayAOpenBoth.*
  action init = oinitWay("pm")
  action step = ostep
  val checks: bool = varChecks
}
module wayAPmDSim {
  import wayAOpenBoth.*
  action init = oinitWay("pmD")
  action step = ostep
  val checks: bool = varChecks
}
// The variant "pass-moves-held": cases (a) to (c) with stops and two replicas in "pmh"; in "pmhD" also D, C's end, B's
// sign-ins, C's ask for A alone and the second start, for cases (d) to (g).
module wayAPmhSim {
  import wayAOpenBoth.*
  action init = oinitWay("pmh")
  action step = ostep
  val checks: bool = heldChecks
}
// "pmhD" from the chain of three (A→B, B→C; A and B gone; C and D running) with a loss of the whole log, whose
// entries the read service writes back from its copies (INFRA-8632 6dd17956 point 3).
module wayAPmhDWSim {
  import wayAOpenBoth.*
  action init = oinitHeld(true)
  action step = any { ostep, ologLoss }
  val checks: bool = heldChecks
}
// "pmhD" where C may also sign in again: VP3's look goes over once the session at the end of the chain runs again.
module wayAPmhDCSim {
  import wayAOpenBoth.*
  action init = nondet chain = Set(true, false).oneOf() oinitHeldP("pmhDC", chain)
  action step = ostep
  val checks: bool = heldChecks
}
module wayAPmhDSim {
  import wayAOpenBoth.*
  action init = oinitHeldD
  action step = ostep
  val checks: bool = heldChecks
}

module wayAOpenBothRuns {
  import wayAOpenBoth.*
  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  action chain: bool = oinitWith(false)
  // The after-end order: C goes back (6); message 7 for A lies in A's mailbox.
  action afterEnd: bool = chain.then(oback("C")).then(omsg("A")).then(ofan).then(ofan)
  // A first: A reads 7 from its own mailbox; B, opened after, has nothing of it.
  run aFirstCaseTest = afterEnd.then(osignin("A")).then(oread("A", 7)).then(osignin("B"))
    .expect(OpenBothCheck and NamedSessionRule and o.copies.get(7).box == "A" and o.dlv == Set((7, "A", "turn"))
      and not(canRead(o, "B", 7)))
  // B first: A's chain ends at B, which reads A's mailbox and confirms 7; A, opened after, sees it as a card.
  run bFirstCaseTest = afterEnd.then(osignin("B")).then(oread("B", 7)).then(osignin("A")).then(ofetch("A", 7))
    .expect(OpenBothCheck and o.dlv == Set((7, "B", "turn"), (7, "A", "card")))
  // Both at the same time: B's host has 7 open when A signs in; B's receipt moves no number, and A acts on 7 too.
  run bothCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(ogive("B", 7)).then(osignin("A"))
    .then(orcpt("B", 7)).then(oread("A", 7))
    .expect(OpenBothCheck and not(noBoth) and o.openAtChange == Set((7, "B")) and o.conf == Set(7))
  // B's library holds 7 but has not given it when A signs in: it drops it, and A acts on 7.
  run libraryDropCaseTest = afterEnd.then(osignin("B")).then(ofetch("B", 7)).then(osignin("A")).then(odrop("B", 7))
    .then(oread("A", 7)).expect(OpenBothCheck and o.dlv == Set((7, "A", "turn")))
  // C moves over again: it had finished A's and B's mailboxes before it went back (6); messages 7 for A and 8 for B
  // lie in their mailboxes; C's sign-in (9) makes both unfinished, and C reads them.
  action overAgain: bool = chain.then(ofinish("C", "A")).then(ofinish("C", "B")).then(oback("C")).then(omsg("A"))
    .then(omsg("B")).then(ofan).then(ofan).then(ofan).then(osignin("C"))
  run overAgainCaseTest = overAgain.then(oread("C", 7)).then(oread("C", 8))
    .expect(OpenBothCheck and not(noOverAgain) and o.dlv == Set((7, "C", "turn"), (8, "C", "turn")))
  // Fault "finished-kept": after C's sign-in A's mailbox still counts as finished, and 7 is left.
  run finishedKeptTest = overAgain.expect(not(NoStranded))
  // INFRA-7180's case: C finished A's mailbox; B is opened again (6) and goes back (7); message 8 for A lies in A's
  // mailbox; B moves over again (9) and ends before reading it; C takes B back (10), and C reads 8.
  action linkAgain: bool = chain.then(ofinish("C", "A")).then(osignin("B")).then(oback("B")).then(omsg("A")).then(ofan)
    .then(ofan).then(ofan).then(osignin("B")).then(oend("B")).then(otake("C", "B"))
  run linkAgainCaseTest = linkAgain.then(oread("C", 8))
    .expect(OpenBothCheck and not(noLinkAgain) and o.copies.get(8).box == "A" and o.dlv == Set((8, "C", "turn")))
  // Fault "later-link-ignored": the later link B to C does not count, A's mailbox stays finished for C, and 8 is left.
  run laterLinkIgnoredTest = linkAgain.expect(not(NoStranded))
  // The second dead end: message 6 for A lies in A's mailbox; then B starts and reads it, or A does.
  action olderMsg: bool = oinitWith(true).then(omsg("A")).then(ofan)
  run olderBStartsCaseTest = olderMsg.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.copies.get(6) == { name: "A", box: "A", dead: true } and not(noOlderB))
  run olderAStartsCaseTest = olderMsg.then(osignin("A")).then(oread("A", 6)).expect(OpenBothCheck and not(noOlderA))
  // Fault "link-before-dead": 7 lies in B's mailbox; A signs in and cannot get it, and nobody reads B's mailbox.
  run linkBeforeDeadTest = afterEnd.then(osignin("A")).expect(not(NoStranded) and not(NamedSessionRule))
  // Fault "handover-only": A stops at its handover (4) and does not get 7.
  run handoverOnlyTest = afterEnd.then(osignin("A")).expect(not(NoStranded))

  // INFRA-6722's question, way (c): B's takeover of A has read A's list and noted A in B's record when B dies; C takes
  // B (B to C at 4); then B's takeover writes A to B (5), since A's list is still A's last entry. A's handover leads to
  // B's older handover. Message 6 for A lies in A's mailbox, and C, which holds A by its record, runs without it.
  action wayCInflight: bool = oinitWay("wayC").then(tStart("B", "A")).then(tNote("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tWrite("B", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run wayCInflightFinding = wayCInflight.expect(not(noOlderTarget) and not(noOrphan) and OpenBothCheck
    and NamedSessionRule and o.copies.get(6) == { name: "A", box: "A", dead: true } and o.rec.names.get("C") == Set("B", "A"))
  // Then B starts and reads 6, or A does.
  run wayCBStartsCaseTest = wayCInflight.then(osignin("B")).then(oread("B", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "B", "turn")))
  run wayCAStartsCaseTest = wayCInflight.then(osignin("A")).then(oread("A", 6))
    .expect(OpenBothCheck and o.dlv == Set((6, "A", "turn")))
  // Where C closes B's record before B's takeover notes A, the note is refused and no handover of A is written.
  run wayCClosedCaseTest = oinitWay("wayC").then(tStart("B", "A")).then(oend("B")).then(tStart("C", "B"))
    .then(tNote("B", "A").fail())
  // With the replicas' retries: B's takeover of A stops after the note, and its look stays open; C takes B (4); a
  // replica goes through B's look again and writes A to B (5), which leads to B's older handover.
  run wayRetryFinding = oinitWay("wayRetry").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A"))
    .then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tRetry("B", "A"))
    .then(tNote("B", "A")).then(tWrite("B", "A")).expect(not(noOlderTarget))
  // A renewal of A's handover (4) after B was replaced by C (5) keeps the number 4, so A's chain still leads to C.
  action renewA: bool = oinitWay("wayRenew").then(otake("B", "A")).then(oend("B")).then(otake("C", "B"))
    .then(renRead("A")).then(renWrite("A"))
  run wayRenewCaseTest = renewA.expect(noOlderTarget and walk(o, "A", o.last + 1).end == "C")
  // Fault "renewal-new-number": the renewal at 6 takes the number 6, and B's handover (5) is older than it.
  run renewalNewNumberTest = renewA.expect(not(noOlderTarget))
}

// Scripted runs of the variant "pass-moves". On a fault's copy its run passes; on the form it fails.
module wayAVariantRuns {
  import wayAOpenBoth.*
  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  // (a) WayC, the holder replaced mid-handover: A→B (5) lands above B→C (4); the look (B, A) stays, message 6 for A
  // lies in A's mailbox. The pass moves the look to C, writes A→C (7), and C reads 6.
  action vA: bool = oinitWay("pm").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(tWrite("B", "A")).then(tCheck("B", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run vAOrphanCaseTest = vA.expect(not(noOlderTarget) and o.rec.looks == Set(("B", "A")) and VP3
    and o.copies.get(6) == { name: "A", box: "A", dead: true })
  run vACaseTest = vA.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tStop("C", "A")).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A")).then(tCheck("C", "A"))
    .then(oread("C", 6)).expect(VP1 and VP2 and VP2Literal and VP3 and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // (b) The retry way: B's takeover stops after the note, C takes B, and the pass moves the look instead of writing
  // A→B over B→C.
  run vBCaseTest = oinitWay("pm").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A"))
    .then(tCheck("C", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(VP1 and VP2 and noRetryOlder and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // (c) The late look: C closes B's record; B's late service writes (B, A), closes A's record and is refused at the
  // note; B→C (4) is written; the pass moves (B, A) to C.
  action vC: bool = oinitWay("pm").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B"))
  run vCLateCaseTest = vC.expect(not(noLateLook) and o.rec.looks == Set(("B", "A")) and VP3)
  run vCCaseTest = vC.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tWrite("C", "A")).then(tCheck("C", "A"))
    .expect(VP1 and VP2 and o.rec.looks == Set() and walk(o, "A", o.last + 1).end == "C"
      and o.rec.names.get("C").contains("A"))
  // (d) Two passes move (B, A) at once; B signs in again and asks for A, a new look (B, A); the late pass's delete
  // leaves the new look.
  action vD: bool = oinitWay("pmD").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B")).then(pMove1(1, "B", "A"))
    .then(pMove1(2, "B", "A")).then(pMove2(1)).then(osignin("B")).then(tStart("B", "A"))
  run vDCaseTest = vD.then(pMove2(2)).expect(o.rec.looks.contains(("B", "A")))
  // Then the takeovers of A by C and by B both finish: two live sessions hold A, and A's chain ends at one of them.
  run vDEndFinding = vD.then(pMove2(2)).then(pStart("C", "A")).then(tNote("C", "A")).then(tWrite("C", "A"))
    .then(tCheck("C", "A")).then(tNote("B", "A")).then(tWrite("B", "A")).then(pStart("B", "A")).then(tNote("B", "A"))
    .then(tWrite("B", "A")).then(tCheck("B", "A")).expect(quiet(o) and not(VP2) and walk(o, "A", o.last + 1).end == "B"
      and VP2R and not(NoTakeLive))
  // F7 "done-at-write": the draft's step; the WayC wait comes back.
  run doneAtWriteTest = oinitWay("pm").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(tWrite("C", "B")).then(tWrite("B", "A")).then(omsg("A"))
    .then(ofan).then(ofan).then(ofan).expect(not(VP1) and not(VP2))
  // F2 "chain-before-write": B's look counts as done by what B's entry was at the note.
  run chainBeforeWriteTest = vA.expect(not(VP1) and not(VP2))
  // F3 "replaced-left-alone": nobody takes the look on.
  run replacedLeftAloneTest = vA.expect(not(VP3))
  // F4 "delete-before-write": the replica stops between its two steps; no look is left.
  run deleteBeforeWriteTest = vA.then(pMove1(1, "B", "A")).then(mStop(1)).expect(not(VP1) and not(VP2))
  // F8 "unversioned-delete": the late pass deletes B's new look.
  run unversionedDeleteTest = vD.then(pMove2(2)).expect(not(o.rec.looks.contains(("B", "A"))))
}

// Scripted runs of the variant "pass-moves-held" (INFRA-8632's condition in full, 1a50d980): cases (a) to (i) and
// h2, and one case for each end of P1's third place, each with P1 as decided (VP1R), the restated P2, VP3 and P3 with
// its exception; faults F9, F10 and F11. On a fault's copy its run passes; on the form it fails.
module wayAHeldRuns {
  import wayAOpenBoth.*
  action oread(r: str, p: int): bool = ofetch(r, p).then(ogive(r, p)).then(orcpt(r, p))
  // The check at the leader and, where it judged the look done, the delete on the version read at the start.
  action tDone(t: str, s: str): bool = tCheck(t, s).then(any { tDelete(t, s), all { o.procSt.get((t, s)) == "idle", o' = o } })
  // A try of t for s after the note: the held read, the write and the check.
  action otry(t: str, s: str): bool = tHeld(t, s).then(tWrite(t, s)).then(tDone(t, s))
  val hProps: bool = VP1R and VP2R and VP3 and LateWriteRepaired and ResignedLookKept and NoTakeLive
  // INFRA-7180's 72ba57cc and cfb0c6a1 on the trace of 29 December: message 7 for A; C ends; D's try for B ends "out",
  // and A, which came with B, stays in D's record with the mark; fan-out copies 7 into C's mailbox. P1 holds by its
  // third place, P2 since D reads nothing of A. Fault P1N leaves D's try unanswered (no mark): P1 fails. Fault P2A
  // hands D copy 7 by the name A: P2 fails. D replaces C and reads copy 7. B signs in again, so A's chain ends at B:
  // B is told of 7 by the sign-in's word, and D still reads nothing; without message 7, A's message after the sign-in
  // lies in B's mailbox, and B reads it.
  action hKept: bool = oinitHeld(true).then(omsg("A")).then(oend("C")).then(tStart("D", "B")).then(tNote("D", "B"))
    .then(tHeld("D", "B")).then(tOut("D", "B")).then(ofan)
  run keptNameCaseTest = hKept.expect(hProps and o.rec.marks.get("D") == Set("A") and not(canRead(o, "D", 7)))
  run outUnansweredFaultTest = hKept.expect(not(VP1R))
  run readNamedMailFaultTest = hKept.then(ofetch("D", 7)).expect(not(VP2R))
  run replacerReadsCaseTest = hKept.then(tStart("D", "C")).then(tNote("D", "C")).then(otry("D", "C")).then(oread("D", 7))
    .expect(hProps and reached(o, 7))
  run signedInAgainCaseTest = hKept.then(osignin("B")).expect(VP2R and toldOf(o, 7) and not(canRead(o, "D", 7)))
  run signedInAgainReadsCaseTest =
    oinitHeld(true).then(oend("C")).then(tStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(tOut("D", "B"))
      .then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(oread("B", 8))
      .expect(VP2R and reached(o, 8) and not(OS.exclude(Set("B")).exists(r => handledBy(o, 8, r))) and not(canRead(o, "D", 8)))
  // Fault P2B: B signs in again, A's message 8 lies in B's mailbox; C's record names B, so the service hands C a page
  // of it: P2 fails.
  run judgeByNamesFaultTest = oinitHeld(true).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(ofetch("C", 8))
    .expect(not(VP2R))
  // INFRA-8632's fbc3ea6d: the service judges a page of 7 for C, C moves back to the old path before the page, then
  // gets it and acts on it; its receipt, judged anew, moves nothing, and the move back has told C's agent of 7.
  run lookThenMoveBackCaseTest = oinitHeld(true).then(omsg("A")).then(ofan).then(olook("C", 7)).then(oback("C"))
    .then(opage("C", 7)).then(ogive("C", 7)).then(orcpt("C", 7)).expect(hProps and not(o.conf.contains(7)) and toldOf(o, 7))
  // J8 "unversioned-delete" where the new words still see it: B ends; C's try for B writes B→C (5) and judges the
  // look done at the leader (B leads to running C); before its delete, B signs in again (its list at 6), which notes
  // the look (C, B) once more, a newer version; the delete is on the version that C's try read at its start. On the
  // form the newer look stays: when B ends again and message 7 for B lies in B's mailbox, C's try writes B→C (8) and
  // C reads 7. Under J8 the delete takes the newer look too: no look is left, C holds B, and 7 lies where nobody reads
  // it, so P1 fails.
  action hResigned: bool = oinitHeld(false).then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B"))
    .then(tHeld("C", "B")).then(tWrite("C", "B")).then(tCheck("C", "B")).then(osignin("B")).then(tDelete("C", "B"))
  run resignedLookKeptCaseTest = hResigned.then(oend("B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
    .then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(oread("C", 7))
    .expect(hProps and o.rec.looks == Set() and reached(o, 7))
  run unversionedDeleteHeldTest = hResigned.then(oend("B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
    .expect(o.rec.looks == Set() and not(ResignedLookKept))
  // INFRA-7180's two orders on hResigned. (1) C ends and D replaces C (C→D at 7) while B runs; the pass moves the
  // look to D, which stands for D, the end of C's chain. (2) B ends and D takes B over above B's sign-in (B→D at 7),
  // so the look for C may go: C's try finds B at running D, which C's record does not name, and the look ends.
  run resignedReplacedReaderCaseTest = hResigned.then(oend("C")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(pMove1(1, "C", "B")).then(pMove2(1))
    .expect(hProps and o.rec.looks == Set(("D", "B")) and o.resigned == Set(("B", "C", 6)))
  run resignedTakenAboveCaseTest = hResigned.then(oend("B")).then(tStart("D", "B")).then(tNote("D", "B"))
    .then(otry("D", "B")).then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tOut("C", "B"))
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set())
  // TLC's case of 09:5xZ under decision (b): from A→B (5), B→C (6), B signs in at 7, B ends, C ends, and C's late try
  // writes B→C (8): the look may go, and B's message 9 stands in C's chain, placed by P1's third place.
  action hGoneReader(p: str): bool = oinitHeldP(p, true).then(osignin("B")).then(oend("B")).then(oend("C"))
    .then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(omsg("B")).then(ofan).then(ofan).then(ofan)
  run resignedGoneReaderCaseTest = hGoneReader("pmhD")
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set() and walk(o, "B", o.last + 1).end == "C")
  // INFRA-7180 (09:42Z): C comes back ("pmhDC") and reads 9 through B→C and its record naming B; or D replaces C
  // (C→D at 10) and reads 9 through the chain B→C→D.
  run resignedGoneReaderBackCaseTest = hGoneReader("pmhDC").then(osignin("C")).then(oread("C", 9))
    .expect(hProps and reached(o, 9))
  run resignedGoneReaderReplacedCaseTest = hGoneReader("pmhD").then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(oread("D", 9)).expect(hProps and reached(o, 9))
  // TLC's pmhDW trace of 30 December (sha 6c88ea61): from A→B (5), B→C (6), B signs in at 7 (the look (C, B) for C,
  // whom B replaced), message 8 for A, B and C end; C's pass for B reads B's list (7); D's try for C writes C→D (9);
  // C's pass writes B→C (10), which leads nowhere (C→D is older); B signs in over it (11), noting no new look, and
  // ends. C's check finds B's own list at the end of B's chain: no handover of B leads to a running session or to a
  // gone one whose record names B, so the look stays (INFRA-7180's 4cf88ee3, e1a90a4c); D's check for C ends its look.
  action hOwnList: bool = oinitHeld(true).then(osignin("B")).then(omsg("A")).then(oend("B")).then(oend("C"))
    .then(pStart("C", "B")).then(tNote("C", "B")).then(tHeld("C", "B")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(tHeld("D", "C")).then(tWrite("D", "C")).then(tWrite("C", "B")).then(osignin("B")).then(oend("B"))
    .then(tDone("C", "B")).then(tDone("D", "C"))
  // The log then holds the five entries after the start that the search allows (APPEND), so D's handover needs one
  // more place. `roomOne` is a step of scripts alone, in no step set and no profile: it raises `base` by one, which
  // stands for a bound of six, only so that this case can show the end that the search stops before. The pass moves
  // the look to D, the end of C's chain; D's try writes B→D (12), and D reads A's message 8 through A→B, B→D.
  action roomOne: bool = o' = { ...o, base: o.base + 1 }
  run ownListKeepsLookCaseTest = hOwnList.then(ofan).then(ofan).then(pMove1(1, "C", "B")).then(pMove2(1))
    .then(pStart("D", "B")).then(tNote("D", "B")).then(tHeld("D", "B")).then(roomOne).then(tWrite("D", "B"))
    .then(tDone("D", "B")).then(oread("D", 8))
    .expect(hProps and o.rec.looks == Set() and o.resigned == Set() and reached(o, 8))
  // Fault own-list-ends-look: C's check takes B's own list as the end of the look, and no look for B is left.
  run ownListEndsLookTest = hOwnList.expect(o.rec.looks == Set() and not(ResignedLookKept))
  // VP3's case of 05:26Z (four lists, A gone): B and C end; B's look for A stays; C, ended, takes B (B→C at 5). The
  // look waits while B's chain ends at gone C. D (the model's fifth session would be E; D plays it) replaces C
  // (C→D at 6); the pass moves the look to D, whose try writes A→D (7); message 8 for A lies in D's mailbox, and D
  // reads it.
  action hGoneEndIn(p: str): bool = oinitHeldP(p, false).then(oend("B")).then(oend("C")).then(tStart("B", "A"))
    .then(tStop("B", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
  action hGoneEnd: bool = hGoneEndIn("pmhD")
  run goneEndWaitsCaseTest = hGoneEnd.expect(hProps and o.rec.looks == Set(("B", "A")))
  run goneEndReplacedCaseTest = hGoneEnd.then(tStart("D", "C")).then(tNote("D", "C")).then(otry("D", "C"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("D", "A")).then(tNote("D", "A")).then(otry("D", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("D", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8))
  // INFRA-8632 b53bee06 on the same case in "pmhDC": C comes back (its list at 6), so B's chain ends at running C; the
  // pass moves the look to C, whose try writes A→C (7); C reads A's message 8.
  run goneEndComesBackCaseTest = hGoneEndIn("pmhDC").then(osignin("C")).then(pMove1(1, "B", "A")).then(pMove2(1))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8))
  // INFRA-8632 6dd17956 point 3: from the chain A→B (5), B→C (6) with A and B gone, the whole log is lost and written
  // back in the order of the entries' first writings: C's list (7) and D's (8), each counting from its new number,
  // and A→B (9) and B→C (10) with the numbers of their first writings, 5 and 6, since the end after the loss is 6. A's
  // chain still ends at C, and C reads A's message 11.
  action hWritten: bool =
    oinitHeld(true).then(ologLoss).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(ofan)
  run writtenBackCaseTest = hWritten.then(oread("C", 11))
    .expect(hProps and reached(o, 11) and walk(o, "A", o.last + 1).end == "C"
      and o.log.get(7) == { kind: "list", sess: "C", to: "", num: 7 } and o.log.get(8) == { kind: "list", sess: "D", to: "", num: 8 }
      and o.log.get(9) == { kind: "hand", sess: "A", to: "B", num: 5 } and o.log.get(10) == { kind: "hand", sess: "B", to: "C", num: 6 })
  // The loss of the log's newest part (INFRA-8632 09:03Z, INFRA-7053 v115): the log keeps 1-4, and A's message takes
  // number 5 again; the read service writes back A→B, first written as 5, above 4, under the new number 6, and B→C
  // as 7. A's chain still ends at C, which reads 5. Fault WB1 writes B→C back first (6), then A→B (7): A's handover
  // is then the younger, A's chain leads nowhere, and P1 fails. Fault WB2 keeps the old numbers: A→B at 6 names 5,
  // the number of A's message at 5, and B→C at 7 names 6. Their order stays, so A's chain still ends at C, C reads 5,
  // and no property breaks: the run shows the shared number with the properties holding, and fails on the form.
  action hTail: bool = oinitHeld(true).then(olose(4)).then(omsg("A")).then(ofan).then(owriteBack).then(ofan).then(ofan)
  run tailWrittenBackCaseTest = hTail.then(oread("C", 5))
    .expect(hProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "C"
      and o.log.get(6) == { kind: "hand", sess: "A", to: "B", num: 6 } and o.log.get(7) == { kind: "hand", sess: "B", to: "C", num: 7 })
  run writebackOrderFaultTest = hTail.expect(not(VP1R) and walk(o, "A", o.last + 1).end == "")
  run writebackNumberFaultTest = hTail.then(oread("C", 5))
    .expect(hProps and reached(o, 5) and walk(o, "A", o.last + 1).end == "C" and o.log.get(5).num == 5
      and o.log.get(6) == { kind: "hand", sess: "A", to: "B", num: 5 } and o.log.get(7) == { kind: "hand", sess: "B", to: "C", num: 6 })
  // The repair behind P2's narrowing (a stopped session's late write is no P2 write): B's try for A is checked, B
  // ends; C replaces B (B→C at 5); the pass moves B's look to C; B's late try writes A→B (6), which leads nowhere by
  // the older B→C. C's look for A writes A→C (7) and ends, and C reads A's message 8. Fault F12 "older-left" ends C's
  // look without the write: A's message lies where nobody reads it, and P1 fails.
  action hLateWrite: bool = oinitHeld(false).then(oend("B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tHeld("B", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(tWrite("B", "A")).then(tDone("B", "A"))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
  run lateWriteRepairedCaseTest = hLateWrite.then(tWrite("C", "A")).then(tDone("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 8))
    .expect(hProps and o.rec.looks == Set() and reached(o, 8) and walk(o, "A", o.last + 1).end == "C")
  run olderLeftFaultTest = hLateWrite.then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .expect(o.rec.looks == Set() and not(VP1R) and not(LateWriteRepaired))
  // (a) WayC: A→B (5) lands above B→C (4) and leads nowhere; the look (B, A) stays, message 6 for A lies in A's
  // mailbox. The pass moves the look to C, whose try finds A leading nowhere and writes A→C (7); C reads 6.
  action hA: bool = oinitWay("pmh").then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A")).then(tHeld("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(tWrite("B", "A")).then(tDone("B", "A")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run hAWaitCaseTest = hA.expect(hProps and not(noOlderTarget) and o.rec.looks == Set(("B", "A")))
  run hACaseTest = hA.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tStop("C", "A")).then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(oread("C", 6)).expect(hProps and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // (b) The retry way: B's takeover stops after the note, C takes B, and the pass moves the look; C writes A→C.
  run hBCaseTest = oinitWay("pmh").then(tStart("B", "A")).then(tNote("B", "A")).then(tStop("B", "A")).then(oend("B"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 6))
    .expect(hProps and noRetryOlder and o.rec.looks == Set() and o.dlv == Set((6, "C", "turn")))
  // (c) The late look: C closes B's record; B's late service writes (B, A) and is refused at the note; B→C (4) is
  // written; the pass moves (B, A) to C, which writes A→C.
  action hC: bool = oinitWay("pmh").then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(otry("C", "B"))
  run hCLateCaseTest = hC.expect(hProps and not(noLateLook) and o.rec.looks == Set(("B", "A")))
  run hCCaseTest = hC.then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(otry("C", "A"))
    .expect(hProps and o.rec.looks == Set() and walk(o, "A", o.last + 1).end == "C" and o.rec.names.get("C").contains("A"))
  // (d) From the four lists: two passes move (B, A) to C at once; B signs in again (6), which notes the look (C, B)
  // for its former reader, and asks for A anew; the late pass's delete leaves the new look.
  action hD: bool = oinitHeld(false).then(oend("B")).then(tStart("C", "B")).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(tNote("C", "B")).then(otry("C", "B")).then(pMove1(1, "B", "A"))
    .then(pMove1(2, "B", "A")).then(pMove2(1)).then(osignin("B")).then(tStart("B", "A")).then(pMove2(2))
  run hDCaseTest = hD.expect(hProps and o.rec.looks == Set(("B", "A"), ("C", "A"), ("C", "B")))
  // C first: C writes A→C (7); B's try then finds A at live C, which B's record does not name: nothing is written,
  // B's look is done, and B is told.
  run hDCFirstCaseTest = hD.then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(tNote("B", "A")).then(tHeld("B", "A")).then(tOut("B", "A"))
    .expect(hProps and not(noHeldB) and o.rec.looks == Set(("C", "B")) and walk(o, "A", o.last + 1).end == "C"
      and not(o.rec.names.get("B").contains("A")) and o.notices == Set(("B", "A", "C", true)))
  // B first: B writes A→B (7); C's try then finds A at live B, which C's record names (C replaced B), and C's look
  // for B is open: A and its look stay with C, and the look waits.
  action hDB: bool = hD.then(tNote("B", "A")).then(otry("B", "A")).then(pStart("C", "A")).then(tNote("C", "A"))
    .then(tHeld("C", "A"))
  run hDBFirstCaseTest = hDB.expect(hProps and walk(o, "A", o.last + 1).end == "B" and o.rec.names.get("C").contains("A")
    and o.rec.looks == Set(("C", "A"), ("C", "B")) and activeLooks(o) == Set() and o.notices == Set())
  // (e) B ends once more after it took A back, and nobody replaces it: C's look for B, noted at B's sign-in, writes
  // B→C (8) and brings A; A's next try finds A at C; message 9 for A comes to C.
  run hECaseTest = hDB.then(oend("B")).then(pStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(ofan).then(ofan).then(oread("C", 9))
    .expect(hProps and not(noE) and o.rec.looks == Set() and o.dlv == Set((9, "C", "turn")))
  // The same from A replaced by B and B by C: B's sign-in (7) takes A back; B ends; C's look writes B→C (8).
  run hE2CaseTest = oinitHeld(true).then(osignin("B")).then(oend("B")).then(pStart("C", "B")).then(tNote("C", "B"))
    .then(otry("C", "B")).then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 9))
    .expect(hProps and not(noE) and o.dlv == Set((9, "C", "turn")))
  // (f) From A replaced by B and B by C: B signs in again (7) and holds A; C ends; D takes C (C→D at 8) and copies
  // C's names, A among them, but reads nothing of A and writes no entry for it; message 9 for A lies in B's mailbox.
  action hF: bool = oinitHeld(true).then(osignin("B")).then(oend("C")).then(tStart("D", "C")).then(tNote("D", "C"))
    .then(otry("D", "C")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
  run hFHoldCaseTest = hF.expect(hProps and o.rec.names.get("D").contains("A") and walk(o, "A", o.last + 1).end == "B"
    and not(canRead(o, "D", 9)) and o.copies.get(9).box == "B")
  // When B is gone, the pass moves C's look for B to D, which writes B→D (10) and reads 9.
  run hFCaseTest = hF.then(oend("B")).then(pMove1(1, "C", "B")).then(pMove2(1)).then(pStart("D", "B"))
    .then(tNote("D", "B")).then(otry("D", "B")).then(ofan).then(oread("D", 9))
    .expect(hProps and not(noF) and o.rec.looks == Set() and o.dlv == Set((9, "D", "turn")))
  // (g) A leads to B (5), B is gone and nobody replaced it; C asks for A alone: nothing is written, C is told where
  // A's mail went and holds no A, and no look stays open. Then C replaces B (6), which brings A, and reads message 7.
  action hG: bool = oinitHeld(false).then(tStart("B", "A")).then(tNote("B", "A")).then(otry("B", "A")).then(oend("B"))
    .then(tStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A")).then(tOut("C", "A"))
  run hGCaseTest = hG.expect(hProps and not(noG) and o.rec.looks == Set() and not(o.rec.names.get("C").contains("A"))
    and o.notices == Set(("C", "A", "B", false)) and o.last == 5)
  run hGLaterCaseTest = hG.then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan).then(oread("C", 7))
    .expect(hProps and walk(o, "A", o.last + 1).end == "C" and o.dlv == Set((7, "C", "turn")))
  // (h) INFRA-7180's first order: message 5 for A lies in A's mailbox; B takes A (A→B at 6) and ends without reading
  // it. C asks for B and for A, two replicas: one closes B's record and notes B and A in C's record; the other reads
  // that A leads to B, which C's record names, so A and its look stay; the first writes B→C (7); A's next try finds A
  // leading to C, and C reads 5.
  action hH: bool = oinitHeld(false).then(omsg("A")).then(ofan).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(otry("B", "A")).then(oend("B")).then(tStart("C", "B")).then(tNote("C", "B")).then(tStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A"))
  run hHStayCaseTest = hH.expect(hProps and not(noHStay) and o.rec.names.get("C").contains("A"))
  run hHCaseTest = hH.then(otry("C", "B")).then(pStart("C", "A")).then(tNote("C", "A")).then(tHeld("C", "A"))
    .then(ofan).then(ofan).then(oread("C", 5))
    .expect(hProps and o.rec.looks == Set() and o.rec.names.get("C").contains("A") and o.dlv == Set((5, "C", "turn")))
  // F10 "out-whatever": A goes out of C's record although it names B; after B→C (7) A leads to C, which does not name
  // it, so nobody reads A's mailbox, and no look is open. P1 as first written holds (no live session holds A); VP1R
  // breaks.
  run outWhateverTest = hH.then(tOut("C", "A")).then(otry("C", "B")).then(ofan).then(ofan)
    .expect(VP1 and not(VP1R) and quiet(o) and not(o.rec.names.get("C").contains("A")))
  // (h2) INFRA-8632's case with D: A leads to B (5), B is gone. C asks for A and for B, D asks for B. A stays with C
  // since C names B; D wins B (B→D at 6); C's try for B finds B at D, which C does not name, and B goes out; A's next
  // try finds A at D, and A goes out too. D ends; no live session holds A.
  action hH2: bool = oinitHeld(false).then(tStart("B", "A")).then(tNote("B", "A")).then(otry("B", "A")).then(oend("B"))
    .then(tStart("C", "A")).then(tNote("C", "A")).then(tStart("C", "B")).then(tNote("C", "B")).then(tStart("D", "B"))
    .then(tNote("D", "B")).then(tHeld("C", "A"))
  run hH2CaseTest = hH2.then(otry("D", "B")).then(tHeld("C", "B")).then(tOut("C", "B")).then(pStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A")).then(tOut("C", "A")).then(oend("D"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .expect(hProps and VP1R and not(noH2) and o.rec.looks == Set() and not(o.rec.names.get("C").contains("A")))
  // F11 "done-while-named": A's look is done while C's record names B; B goes out; D ends; C holds A for ever, and
  // A's chain ends at D. Message 7 for A lies in D's mailbox, and C, a running holder of A without the mark, keeps
  // P1's third place from applying: P1 breaks.
  run doneWhileNamedTest = hH2.then(otry("D", "B")).then(tHeld("C", "B")).then(tOut("C", "B")).then(oend("D"))
    .then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .expect(quiet(o) and not(VP1R))
  // (i) INFRA-7180's second order, a limit of the design: A→B (6) lands above B→C (5), so A leads nowhere; the pass
  // moves B's look to C; C's try reads "nowhere"; B signs in again (7), so A leads to live B; message 8 for A lies in
  // B's mailbox; C's write A→C (9), whose condition is A's last entry alone, takes A's mail from B, which P3's
  // exception allows. After C's check and B's heartbeat: P1, the restated P2 and VP3 hold, B reads 8, and B is told
  // that A's mail goes to C.
  action hI: bool = oinitHeld(false).then(tStart("B", "A")).then(oend("B")).then(tNote("B", "A")).then(tHeld("B", "A"))
    .then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B"))
    .then(tWrite("B", "A")).then(tDone("B", "A")).then(pMove1(1, "B", "A")).then(pMove2(1)).then(pStart("C", "A"))
    .then(tNote("C", "A")).then(tHeld("C", "A")).then(osignin("B")).then(omsg("A")).then(ofan).then(ofan).then(ofan)
    .then(ofan).then(tWrite("C", "A"))
  run hILimitCaseTest = hI.expect(NoTakeLive and o.took == Set() and o.limit == Set(("B", "A"))
    and walk(o, "A", o.last + 1).end == "C")
  run hICaseTest = hI.then(tDone("C", "A")).then(obeat("B", "A")).then(ofan).then(oread("B", 8))
    .expect(hProps and quiet(o) and o.notices == Set(("B", "A", "C", true)) and o.dlv == Set((8, "B", "turn")))
  // F9 "write-over-live": after (d) with C first, B's try goes on although A leads to live C; its first write fails
  // on A's last entry, the pass tries again and writes A→B (8).
  run writeOverLiveTest = hD.then(pStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A"))
    .then(tNote("B", "A")).then(tHeld("B", "A")).then(tWrite("B", "A")).then(pStart("B", "A")).then(tNote("B", "A"))
    .then(tHeld("B", "A")).then(tWrite("B", "A")).expect(not(NoTakeLive))
  // P1's third place, one case for each end (INFRA-7180's cc5d553f). Message 5 for A lies unread in A's mailbox, and
  // no live session holds A. The chain ends at A itself (A is gone, with no handover): C replaces A and reads 5.
  action endSelf: bool = oinitHeld(false).then(omsg("A")).then(ofan)
  run p1EndSelfStateCaseTest = endSelf.expect(hProps and quiet(o) and placedBy(o, 5, 2)
    and walk(o, "A", o.last + 1).end == "A")
  run p1EndSelfCaseTest = endSelf.then(tStart("C", "A")).then(tNote("C", "A")).then(otry("C", "A")).then(ofan)
    .then(oread("C", 5)).expect(hProps and o.dlv == Set((5, "C", "turn")))
  // The chain ends at a gone session whose record names A: B takes A (A→B at 6) and ends before it reads 5; C replaces
  // B (B→C at 7), gets A by B's record, and reads 5.
  action endGone: bool = oinitHeld(false).then(omsg("A")).then(ofan).then(tStart("B", "A")).then(tNote("B", "A"))
    .then(otry("B", "A")).then(oend("B"))
  run p1EndGoneStateCaseTest = endGone.expect(hProps and quiet(o) and placedBy(o, 5, 2)
    and walk(o, "A", o.last + 1).end == "B")
  run p1EndGoneCaseTest = endGone.then(tStart("C", "B")).then(tNote("C", "B")).then(otry("C", "B")).then(ofan)
    .then(ofan).then(oread("C", 5)).expect(hProps and o.rec.names.get("C").contains("A") and o.dlv == Set((5, "C", "turn")))
}

// Module wayABehind: a session that is behind and its mark, in their smallest form (draft v68 lines 230 and 236 with
// INFRA-7180's dispatch://INFRA-8632/comment/af17dd0b-7db4-4a7a-8a94-fe95d8671285; draft v70's rewrite of the mark to
// the session's last written copy; draft v101 point 2, "The same comparison is made for each mark" and "A new
// session's mark says that it is new"). One session S is behind from the log's start: its mark, under a key of its
// own, holds the place from which its copies are owed and the list of topics that counted there. The old-log reader
// goes through the log in order and keeps its place, its list and the copies that it has read but not yet written in
// memory only. It writes each copy, then the session's row, as single writes. It may rewrite the mark, place and list
// together, to the row's message and the list in force there. A stop drops its memory; the next owner reads from the
// mark, applies each change of the list on the way, and adds no copy of a message that is not above the one in the
// row. The log removes its first entries by age at any time, and a server that lost its files can lead, which begins
// after the log's last number. At S's turn, a place below the log's first number gets S the gap entry, written like a
// copy, and the reader goes on at the first number, but only after a look at the slice's own place that came after
// its reading of the first number and showed no sign; a sign stops every write. S's mark says that S is new until its
// first copy is written; a new session hears of the gap only if its turn comes more than ten minutes after its first
// list was stored (by the log leader's clock; INFRA-7180's 2dfa83e1, an hour before). Once the reader has passed the
// log's end with every copy and row written, the session has caught
// up and its mark is deleted. Not modelled: the slice and its other sessions, the write of the mark when the session
// falls behind, passes and their window (v70, v71), two owners writing at once, the answers of the owner condition
// (the lower number, 10071), time but for "ten minutes after S's first list", and the renewal of S's list (its newest list
// is always in the log). Faults: MK1 rewrites the mark to the reader's read place, MK2 lets the next owner start at
// the row's message with the mark's list, MK3 compares no mark with the first number, MK4 tells a new session of no
// gap, MK5 goes on at the first number with no look at the slice's place after its reading.
module wayABehind {
  import waFault.*

  pure val N = 5
  pure val L0 = Set("A")
  pure val STOPS = 2
  pure val AGES = 3
  // A log entry: a message of one topic ("msg"), or S's whole list of topics ("list").
  type LEnt = { kind: str, topics: Set[str] }
  // The session's row: its newest copy's number and that copy's place in the log (for a gap entry, the last number
  // that ended unread).
  type Row = { num: int, place: int }
  type Mark = { on: bool, place: int, list: Set[str] }
  // The reader's memory: whether it runs, the last place it read, the list in force there, the places read and not
  // yet copied, the number of the last copy that it knows, and the log's first number that it read below its place
  // and that waits for the look at the slice's place (0: none).
  // `top`: the place of the newest copy that a refusal showed it (0: none); the reader reads nothing at or below it.
  type Rd = { up: bool, pos: int, list: Set[str], buf: List[int], known: int, seen: int, top: int }

  var log: List[LEnt]
  // S's mailbox: the log place of each copy, in the order of their numbers; a gap entry stands as -g, where g is the
  // last number that ended unread.
  var mbox: List[int]
  var row: Row
  var mark: Mark
  var rd: Rd
  var stops: int
  // The log's first number at its leader.
  var first: int
  // S's mark says that S came as a new session, not behind by a move or a full store.
  var fresh: bool
  // More than ten minutes have passed since S's first list was stored. The model's only clock; HOUR, the place's
  // hourly rewrite, plays no part here.
  var waited: bool
  // A server that lost its files leads: the slice's own place lies below the first number and is young, so the look
  // at it shows the sign.
  var lost: bool
  // The sign stands: nothing more is written.
  var signed: bool
  // Ghost: the log's first number by age alone, and that number when the ten minutes passed (0: not yet).
  var aged: int
  var pre: int

  pure val ENTS: Set[LEnt] = Set(
    { kind: "msg", topics: Set("A") }, { kind: "msg", topics: Set("B") },
    { kind: "list", topics: Set("A", "B") }, { kind: "list", topics: Set("A") },
  )
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def pl(x: int): int = if (x < 0) 0 - x else x
  // S's list after the entries up to place p.
  pure def listAt(l: List[LEnt], p: int): Set[str] =
    range(0, p).foldl(L0, (acc, i) => if (l[i].kind == "list") l[i].topics else acc)
  // S is owed the message at place p if it follows its topic by the list in force there.
  pure def owed(l: List[LEnt], p: int): bool = l[p - 1].kind == "msg" and l[p - 1].topics.subseteq(listAt(l, p))
  pure def inList(xs: List[int], p: int): bool = xs.indices().exists(i => xs[i] == p)
  // A gap entry in xs tells that place p ended unread.
  pure def tells(xs: List[int], p: int): bool = xs.indices().exists(i => xs[i] < 0 and p <= 0 - xs[i])
  def copied(p: int): bool = inList(mbox, p)
  def lastPlace: int = if (mbox.length() == 0) 0 else pl(mbox[mbox.length() - 1])
  // Where the next owner starts reading after a stop.
  def startAt: int = if (FAULT == "start-at-row") row.place else mark.place

  action unchangedAll = all {
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, first' = first, fresh' = fresh,
    waited' = waited, lost' = lost, signed' = signed, aged' = aged, pre' = pre,
  }
  action keepWorld = all { log' = log, first' = first, fresh' = fresh, waited' = waited, lost' = lost, aged' = aged, pre' = pre }

  action initWith(l: List[LEnt], f: bool): bool = all {
    log' = l, mbox' = [], row' = { num: 0, place: 0 }, mark' = { on: true, place: 0, list: L0 },
    rd' = { up: true, pos: 0, list: L0, buf: [], known: 0, seen: 0, top: 0 }, stops' = 0, first' = 1, fresh' = f,
    waited' = false, lost' = false, signed' = false, aged' = 1, pre' = 0,
  }
  action init =
    nondet es = 1.to(N).setOfMaps(ENTS).oneOf()
    nondet f = Set(false, true).oneOf()
    initWith(range(1, N + 1).foldl([], (acc, i) => acc.append(es.get(i))), f)

  // The log removes its first entry by its age.
  action age: bool = all {
    aged <= AGES, aged' = aged + 1, first' = max2(first, aged + 1),
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, fresh' = fresh, waited' = waited,
    lost' = lost, signed' = signed, pre' = pre,
  }
  // A server that lost its files leads: it begins after the log's last number.
  action lose: bool = all {
    not(lost), first' = N + 1, lost' = true,
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, fresh' = fresh, waited' = waited,
    signed' = signed, aged' = aged, pre' = pre,
  }
  // More than ten minutes pass after S's first list was stored.
  action tenMinutes: bool = all {
    fresh, not(waited), waited' = true, pre' = aged,
    log' = log, mbox' = mbox, row' = row, mark' = mark, rd' = rd, stops' = stops, first' = first, fresh' = fresh,
    lost' = lost, signed' = signed, aged' = aged,
  }

  // The reader goes on at the first number f that it read: S gets the gap entry, unless S is new and its turn comes
  // within the ten minutes (fault MK4: whenever S is new), or S's row has reached the last number that ended. Fault MK3
  // writes no gap entry.
  def isNew: bool = fresh and row.num == 0
  def onAt(f: int): Rd =
    val g = f - 1
    val tell = (not(isNew) or (waited and FAULT != "new-never-told")) and row.place < g and FAULT != "mark-not-compared"
    { ...rd, pos: g, list: listAt(log, g), buf: if (tell) rd.buf.append(0 - g) else rd.buf, seen: 0 }
  // The reader reads the next entry: a list changes its list; a message of a topic on it, above the row's message,
  // waits to be copied. An entry below the log's first number has ended: the reader notes the first number and waits
  // for the look at the slice's place (fault MK5 goes on at once).
  action read: bool =
    val p = rd.pos + 1
    val e = log[p - 1]
    val adds = e.kind == "msg" and e.topics.subseteq(rd.list) and p > row.place
      and (FAULT == "refusal-drops-first-only" or p > rd.top)
    all {
      rd.up, not(signed), rd.seen == 0, rd.pos < N,
      rd' =
        if (p < first) (if (FAULT == "gap-without-look") onAt(first) else { ...rd, seen: first })
        else { ...rd, pos: p, list: if (e.kind == "list") e.topics else rd.list, buf: if (adds) rd.buf.append(p) else rd.buf },
      mbox' = mbox, row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
    }
  // The look at the slice's own place, after the reading: a sign stops every write; else the reader goes on.
  action look: bool = all {
    rd.up, not(signed), rd.seen > 0,
    if (lost) all { signed' = true, rd' = rd } else all { signed' = false, rd' = onAt(rd.seen) },
    mbox' = mbox, row' = row, mark' = mark, stops' = stops, keepWorld,
  }
  // A copy or a gap entry, on the condition that the last copy is the one the reader knows. A refusal reads the copy
  // that stands there, and every waiting copy at or below it counts as there already (the draft's skip: nothing that
  // is not above the newest copy is written); else the copy is sent again on it. Fault MK6 "refusal-drops-first-only"
  // drops only the first waiting copy, and the next one is written again.
  pure def notAbove(buf: List[int], top: int): List[int] = buf.select(x => pl(x) > top)
  action writeCopy: bool =
    val p = rd.buf.head()
    all {
      rd.up, not(signed), rd.buf.length() > 0,
      if (mbox.length() == rd.known) all { mbox' = mbox.append(p), rd' = { ...rd, buf: rd.buf.tail(), known: rd.known + 1 } }
      else all { mbox' = mbox, rd' = { ...rd, known: mbox.length(), top: max2(rd.top, lastPlace),
        buf: if (FAULT == "refusal-drops-first-only") (if (lastPlace >= pl(p)) rd.buf.tail() else rd.buf)
          else notAbove(rd.buf, lastPlace) } },
      row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
    }
  // The row, after its copy.
  action writeRow: bool = all {
    rd.up, not(signed), rd.known > row.num, rd.known <= mbox.length(),
    row' = { num: rd.known, place: pl(mbox[rd.known - 1]) },
    mbox' = mbox, mark' = mark, rd' = rd, stops' = stops, signed' = signed, keepWorld,
  }
  // The rewrite of the mark (at most once a minute; time is not modelled): place and list together, to the row's
  // message and the list in force there. Fault MK1 takes the reader's read place and list.
  action rewriteMark: bool =
    val nm = if (FAULT == "mark-to-read-place") { ...mark, place: rd.pos, list: rd.list }
      else { ...mark, place: row.place, list: listAt(log, row.place) }
    all {
      rd.up, not(signed), mark.on, nm != mark, mark' = nm,
      mbox' = mbox, row' = row, rd' = rd, stops' = stops, signed' = signed, keepWorld,
    }
  action stop: bool = all {
    rd.up, stops < STOPS, rd' = { ...rd, up: false }, stops' = stops + 1,
    mbox' = mbox, row' = row, mark' = mark, signed' = signed, keepWorld,
  }
  // The next owner reads the mark and the row, and goes on from the mark with its list.
  action start: bool = all {
    not(rd.up), mark.on, rd' = { up: true, pos: startAt, list: mark.list, buf: [], known: row.num, seen: 0, top: 0 },
    mbox' = mbox, row' = row, mark' = mark, stops' = stops, signed' = signed, keepWorld,
  }
  // Caught up: the reader has passed the log's end, and every copy and its row are written. The mark is deleted.
  action catchUp: bool = all {
    rd.up, not(signed), mark.on, rd.pos == N, rd.buf.length() == 0, row.num == mbox.length(),
    mark' = { ...mark, on: false },
    mbox' = mbox, row' = row, rd' = rd, stops' = stops, signed' = signed, keepWorld,
  }
  action idle: bool = all { not(mark.on) or signed, unchangedAll }
  action step = any { read, look, writeCopy, writeRow, rewriteMark, stop, start, catchUp, age, lose, tenMinutes, idle }

  // No owed message is left that no owner copies or tells any more: each one is copied, or told by a gap entry or by
  // the sign, or ended by age before a new session's ten minutes passed, or waits in the running reader's memory, or lies
  // above the place from which the running reader or the next owner goes on. (The names start with "Behind" so that
  // `--match=Behind$` picks the runs alone.)
  val BehindNoLoss: bool = 1.to(N).forall(p => not(owed(log, p)) or copied(p) or tells(mbox, p) or signed
    or (fresh and p < (if (waited) pre else aged)) or (
      if (not(mark.on)) false
      else if (rd.up) inList(rd.buf, p) or tells(rd.buf, p) or p > rd.pos
      else p > max2(startAt, row.place)))
  val BehindNoRepeat: bool = mbox.indices().forall(i => mbox.indices().forall(j => i == j or mbox[i] != mbox[j]))
  val BehindOrder: bool = mbox.indices().forall(i => mbox.indices().forall(j => i >= j or pl(mbox[i]) < pl(mbox[j])))
  // A new session hears of a gap before its first copy only once the ten minutes have passed.
  val BehindNoEarlyGap: bool = not(fresh) or waited or mbox.indices().forall(i =>
    mbox[i] >= 0 or mbox.indices().exists(j => j < i and mbox[j] >= 0))
  // A gap entry tells only numbers that ended by age, never what a server that lost its files no longer has.
  val BehindNoGapForLoss: bool = mbox.indices().forall(i => mbox[i] >= 0 or 0 - mbox[i] < aged)
  val behindChecks: bool = BehindNoLoss and BehindNoRepeat and BehindOrder and BehindNoEarlyGap and BehindNoGapForLoss

  // Observations: a stop after the mark moved; a stop between a copy and its row; a stop with a change of the list
  // between the mark's place and the row's message; a session that caught up after a stop; a gap entry; the sign.
  val movedStopSeen: bool = not(rd.up) and mark.place > 0
  val copyRowStopSeen: bool = not(rd.up) and mbox.length() > row.num
  val addedBetweenSeen: bool = not(rd.up) and range(mark.place, row.place).foldl(false, (acc, i) =>
    acc or (log[i].kind == "list" and log[i].topics != mark.list))
  val caughtUpSeen: bool = not(mark.on) and stops > 0
  val agedGapSeen: bool = mbox.indices().exists(i => mbox[i] < 0)
  val lostSignSeen: bool = signed
  val noMovedStop: bool = not(movedStopSeen)
  val noCopyRowStop: bool = not(copyRowStopSeen)
  val noAddedBetween: bool = not(addedBetweenSeen)
  val noCaughtUp: bool = not(caughtUpSeen)
  val noAgedGap: bool = not(agedGapSeen)
  val noLostSign: bool = not(lostSignSeen)
}

// Scripted runs of module wayABehind. Each case run (`...CaseBehind`) passes on the form; each fault's run
// (`...FaultBehind`) passes on its copy and fails on the form.
module wayABehindRuns {
  import wayABehind.*

  pure val mA: LEnt = { kind: "msg", topics: Set("A") }
  pure val mB: LEnt = { kind: "msg", topics: Set("B") }
  pure val lAB: LEnt = { kind: "list", topics: Set("A", "B") }
  // A stop between a copy and its row, after the mark moved: the next owner's copy is refused and finds it.
  run copyRowStopCaseBehind =
    initWith([mA, mA, mB, mA, mA], false).then(read).then(writeCopy).then(writeRow).then(rewriteMark)
      .then(read).then(writeCopy).then(stop).then(start).then(read).then(writeCopy).then(writeRow)
      .then(read).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [1, 2, 4, 5])
  // B is added between the mark's place and the row's message: the next owner reads from the mark, applies the list,
  // and copies u5 (topic B).
  action addedBefore: bool =
    initWith([mA, lAB, mB, mA, mB], false).then(read).then(writeCopy).then(writeRow).then(rewriteMark)
      .then(read).then(read).then(writeCopy).then(writeRow).then(stop).then(start)
  run addedBetweenCaseBehind =
    addedBefore.then(read).then(read).then(read).then(read).then(writeCopy).then(writeRow).then(writeCopy)
      .then(writeRow).then(catchUp).expect(behindChecks and not(mark.on) and mbox == [1, 3, 4, 5])
  // Fault MK2: the next owner starts at the row's message (3) with the mark's list (A): u5 (topic B) is passed.
  run startAtRowFaultBehind = addedBefore.then(read).then(read).expect(not(BehindNoLoss))
  // Fault MK1: the reader has read u1 and u2 and written u1 and its row; the mark goes to its read place (2), and a
  // stop drops u2.
  run readPlaceFaultBehind =
    initWith([mA, mA, mA, mA, mA], false).then(read).then(read).then(writeCopy).then(writeRow).then(rewriteMark).then(stop)
      .expect(not(BehindNoLoss))
  // The same on the form: the mark goes to u1, and the next owner copies u2.
  run readPlaceCaseBehind =
    initWith([mA, mA, mA, mA, mA], false).then(read).then(read).then(writeCopy).then(writeRow).then(rewriteMark).then(stop)
      .then(start).then(read).then(writeCopy).then(writeRow).expect(behindChecks and mbox == [1, 2])
  // Row 4 of INFRA-8632 81d4fa47: S is behind (not new), and u1 and u2 end by age before its turn. At its turn the
  // reader reads the first number (3), its look at the slice's place shows no sign, and it writes S the gap entry for
  // 2 and goes on at u3.
  action agedMark: bool = initWith([mA, mA, mA, mA, mA], false).then(age).then(age).then(read).then(look)
  run agedMarkCaseBehind =
    agedMark.then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy)
      .then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [-2, 3, 4, 5])
  // Fault MK3: no mark is compared with the first number, and S hears nothing of u1 and u2.
  run agedMarkFaultBehind = agedMark.expect(not(BehindNoLoss))
  // Draft v101: a server that lost its files leads, and S's place lies below its first number (6). The look at the
  // slice's place after the reading shows the sign, and nothing is written.
  run lostMarkCaseBehind =
    initWith([mA, mA, mA, mA, mA], false).then(lose).then(read).then(look).expect(behindChecks and signed and mbox == [])
  // Fault MK5: the reader goes on at the first number with no look after its reading, and S's gap entry tells u1 to
  // u5, which the other servers hold.
  run lostMarkFaultBehind =
    initWith([mA, mA, mA, mA, mA], false).then(lose).then(read).then(writeCopy).expect(not(BehindNoGapForLoss))
  // A new session: u1 and u2 end before its turn, which comes within ten minutes after its first list: no gap, and it
  // starts at u3.
  run newSessionCaseBehind =
    initWith([mA, mA, mA, mA, mA], true).then(age).then(age).then(read).then(look).then(read).then(writeCopy)
      .then(writeRow).then(read).then(writeCopy).then(writeRow).then(read).then(writeCopy).then(writeRow).then(catchUp)
      .expect(behindChecks and not(mark.on) and mbox == [3, 4, 5])
  // A new session waits for a full store more than ten minutes, and u1 and u2 end meanwhile: its turn writes the gap
  // entry for 2.
  action lateNew: bool = initWith([mA, mA, mA, mA, mA], true).then(tenMinutes).then(age).then(age).then(read).then(look)
  run lateNewCaseBehind = lateNew.then(writeCopy).then(writeRow).expect(behindChecks and mbox == [-2])
  // Fault MK4: a new session never hears of a gap, and u1 and u2 are lost untold.
  run lateNewFaultBehind = lateNew.expect(not(BehindNoLoss))
  // TLC's case of 29 December (12:0xZ): copies 1 and 2 are written, the row is not; the reader stops; the next owner
  // reads 1 and 2 again from the mark, and its first write is refused on the mailbox's two copies. Both waiting copies
  // count as there already, and nothing is written twice. Fault MK6 drops only 1, writes 2 again, and BehindNoRepeat
  // breaks.
  action refusedRestart: bool = initWith([mA, mA, mA, mA, mA], false).then(read).then(writeCopy).then(read)
    .then(writeCopy).then(stop).then(start).then(read).then(read).then(writeCopy)
  run refusedRestartCaseBehind = refusedRestart.expect(behindChecks and mbox == [1, 2] and rd.buf == [])
  run refusalDropsFirstOnlyFaultBehind = refusedRestart.then(writeCopy).expect(not(BehindNoRepeat))
  // TLC's second order: the next owner reads 1 alone, is refused on the mailbox's two copies, and reads 2 after; 2 is
  // not above the newest copy the refusal showed, so it is not read for copying. Under MK6 2 is written again.
  action refusedEarly: bool = initWith([mA, mA, mA, mA, mA], false).then(read).then(writeCopy).then(read)
    .then(writeCopy).then(stop).then(start).then(read).then(writeCopy).then(read)
  run refusedEarlyCaseBehind = refusedEarly.expect(behindChecks and mbox == [1, 2] and rd.buf == [])
  run refusedEarlyFaultBehind = refusedEarly.then(writeCopy).expect(not(BehindNoRepeat))
}

// Module wayARow: row 1 of INFRA-8632 81d4fa47 (draft v101, "What has ended by age is no sign of a fault"; draft v102,
// dispatch://INFRA-8632/comment/50f6b2e8-f8a4-4f3f-8d53-9a40d170eeae). A session's row in envoy_fanout holds the
// number of its newest copy and, as a value of its own, that copy's stored time. At each entry that fan-out meets on
// the session's list subject it writes the row again, unchanged, also when the list was only written again for its
// age; the row lives 144 hours from its last write. The list is written again every 6 hours while the agent is
// present or marked, and at its sign-in. If fan-out meets a list and finds no row, it writes the session the gap entry,
// which brings the row back. Fan-out's next copy is written on the condition of the row's number; when that copy has
// ended, NATS refuses with 0, and the row's copy time decides: 71 hours old or older, the copy has ended by age; younger
// is the sign. When the agent asks, the read service answers by its place: the next copy or gap entry that the
// mailbox still has; else the row decides: at the row's number everything was handled ("nothing"), below it copies
// have ended unread (the gap); with no row, "unknown". One session S, its list stated at time 0; time in hours; no
// damage, so no sign is right. Not modelled: the alert's condition on the slice's place, and lists that rest on none.
// Faults: RW1 row-lives-72, the row lives 72 hours; RW2 renewal-time-as-copy, a renewal writes its own time as the
// copy's.
module wayARow {
  import waFault.*

  pure val AGE = 72
  pure val AGE71 = 71
  pure val ROWLIFE = if (FAULT == "row-lives-72") 72 else 144
  // A copy or a gap entry in S's mailbox, with its store time.
  type RItem = { t: int, gap: bool }
  // `items`: S's mailbox by number from 1. `first`: the mailbox's first number; the items below it have ended by age.
  // `row`: S's row: its newest item's number and stored time, and when the row was last written. `still`: fan-out
  // stands still and meets no entry. `listAt`: when S's newest list entry was stored. `place`: the number of the last
  // item that S's agent finished. `answer`: the read service's last answer to S ("": none yet).
  type RState = {
    now: int, items: List[RItem], first: int, row: { on: bool, num: int, ct: int, at: int }, present: bool,
    still: bool, listAt: int, place: int, answer: str, signed: bool,
  }
  var rs: RState

  // Fan-out has met S's first list: the row with the number 0.
  action rinit: bool = rs' = {
    now: 0, items: [], first: 1, row: { on: true, num: 0, ct: 0, at: 0 }, present: true, still: false, listAt: 0,
    place: 0, answer: "", signed: false,
  }
  // h hours pass: items and the row end by their age.
  action rpass(h: int): bool =
    val t = rs.now + h
    rs' = {
      ...rs, now: t, first: rs.items.indices().fold(1, (f, i) => if (rs.items[i].t + AGE <= t) f + 1 else f),
      row: { ...rs.row, on: rs.row.on and t < rs.row.at + ROWLIFE },
    }
  // Fan-out meets S's list entry: it writes the row again, unchanged (fault RW2 writes the renewal's time as the
  // copy's); with no row, the gap entry.
  def met(s: RState): RState =
    if (s.row.on) { ...s, row: { ...s.row, at: s.now, ct: if (FAULT == "renewal-time-as-copy") s.now else s.row.ct } }
    else {
      ...s, items: s.items.append({ t: s.now, gap: true }),
      row: { on: true, num: s.items.length() + 1, ct: s.now, at: s.now },
    }
  // S's list is written again (while the agent is present or marked), or at its sign-in; fan-out meets it unless it
  // stands still.
  def listed(s: RState): RState = if (s.still) { ...s, listAt: s.now } else met({ ...s, listAt: s.now })
  action rrenew: bool = all { rs.present, rs' = listed(rs) }
  action rleave: bool = all { rs.present, rs' = { ...rs, present: false } }
  action rback: bool = all { not(rs.present), rs' = listed({ ...rs, present: true }) }
  action rstill: bool = all { not(rs.still), rs' = { ...rs, still: true } }
  // Fan-out goes on and meets S's newest list entry, if the log still holds it.
  action rgo: bool = all {
    rs.still, rs' = if (rs.now < rs.listAt + AGE) met({ ...rs, still: false }) else { ...rs, still: false },
  }
  // Fan-out writes S's next copy on the condition of its row's number. If that copy has ended, NATS refuses with 0:
  // the row's copy time 71 hours old or older says it ended by age, and the copy is written on 0; younger is the sign.
  action rcopy: bool = all {
    rs.row.on, not(rs.still), not(rs.signed),
    rs' =
      if (rs.row.num == 0 or rs.row.num >= rs.first or rs.row.ct + AGE71 <= rs.now)
        { ...rs, items: rs.items.append({ t: rs.now, gap: false }), row: { on: true, num: rs.items.length() + 1, ct: rs.now, at: rs.now } }
      else { ...rs, signed: true },
  }
  // S's agent finishes its next item, which the mailbox still has.
  action rread: bool = all {
    rs.place < rs.items.length(), rs.place + 1 >= rs.first, rs' = { ...rs, place: rs.place + 1 },
  }
  // S's agent asks, and the read service answers.
  action rask: bool =
    val a =
      if (rs.place < rs.items.length() and rs.place + 1 >= rs.first) (if (rs.items[rs.place].gap) "gap" else "copy")
      else if (rs.row.on) (if (rs.row.num > rs.place) "gap" else "nothing")
      else "unknown"
    rs' = { ...rs, answer: a }

  // An unread copy that ended: a copy above S's place that the mailbox no longer has.
  def unreadEnded: bool = rs.items.indices().exists(i => i >= rs.place and not(rs.items[i].gap) and i + 1 < rs.first)
  // "Nothing" only when S's agent has finished every copy.
  val RowNoSilentLoss: bool = rs.answer != "nothing" or rs.items.indices().forall(i => i < rs.place or rs.items[i].gap)
  // A gap or "unknown" only when a copy ended unread.
  val RowNoFalseGap: bool = not(rs.answer == "gap" or rs.answer == "unknown") or unreadEnded
  // No damage is modelled, so no sign is right.
  val RowNoFalseSign: bool = not(rs.signed)
  val rowChecks: bool = RowNoSilentLoss and RowNoFalseGap and RowNoFalseSign
}

// Scripted runs of module wayARow (INFRA-8632's 824f3f7a: "a session without mail for five days whose list is renewed
// hears 'nothing', with no alert. The same with one unread copy that has ended hears of a gap"). Each case run
// (`...CaseRow`) passes on the form; each fault's run (`...FaultRow`) passes on its copy and fails on the form.
module wayARowRuns {
  import wayARow.*

  action six: bool = rpass(6).then(rrenew)
  action day: bool = six.then(six).then(six).then(six)
  action fiveDays: bool = day.then(day).then(day).then(day).then(day)
  action away72: bool = rpass(6).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6))
    .then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6)).then(rpass(6))
  run quietCaseRow = rinit.then(fiveDays).then(rask).expect(rowChecks and rs.answer == "nothing")
  // An agent suspended (marked) for five days with one unread copy, which ends after 72 hours.
  run suspendedCaseRow = rinit.then(rcopy).then(fiveDays).then(rask).expect(rowChecks and rs.answer == "gap")
  // The agent read its copy before it was suspended: "nothing".
  run readCaseRow = rinit.then(rcopy).then(rread).then(fiveDays).then(rask).expect(rowChecks and rs.answer == "nothing")
  // Draft v101: an agent with nothing unread is away 72 hours, its list unrenewed, and signs in again; the row still
  // stands when fan-out meets the new list, and the agent hears "nothing".
  action away: bool = rinit.then(rleave).then(away72).then(rback).then(rask)
  run awayCaseRow = away.expect(rowChecks and rs.answer == "nothing")
  // Fault RW1: the row ended at 72 hours, fan-out writes the gap entry, and the agent hears of a gap that is none.
  run awayFaultRow = away.expect(not(RowNoFalseGap))
  // The same with fan-out standing still 72 hours from the last renewal that it met.
  action stillOn: bool = rinit.then(six).then(rstill).then(day).then(day).then(day).then(rgo).then(rask)
  run stillCaseRow = stillOn.expect(rowChecks and rs.answer == "nothing")
  run stillFaultRow = stillOn.expect(not(RowNoFalseGap))
  // Draft v102: the last copy is 80 hours old and has ended; the row was renewed an hour ago; the next copy is refused
  // with 0. The row's copy time says that the copy ended by age, and the next copy is written.
  action oldCopy: bool =
    rinit.then(rcopy).then(day).then(day).then(day).then(six).then(rpass(1)).then(rrenew).then(rpass(1)).then(rcopy)
  run oldCopyCaseRow = oldCopy.expect(rowChecks and rs.items.length() == 2)
  // Fault RW2: the renewal wrote its own time as the copy's, so the copy looks an hour old, and the sign stops fan-out.
  run oldCopyFaultRow = oldCopy.expect(not(RowNoFalseSign))
}

// The search of module wayAMoves with every rule of the start place on: one move onto the new path; up to three
// messages of topics A and B, and the old side's deliveries before the move; two lists that the library states
// anew (a topic followed or ended, or a renewal); one stop of the read service; one stop of fan-out's owner; one loss
// of fan-out's bucket, while its slice stands at the log's end (a lagging slice loses mail to the one look's gap,
// which is not this rule); one backup and restore of the log and the records; the agent away once; up to three steps
// of 40 hours, each while fan-out has handled the whole log (it lags minutes, not days). The move back, the tool, the
// session's reads, suspensions and former owners are left out.
module wayAMovesTlc {
  import wayAMoves.*
  var b: { msg: int, st: int, rss: int, stop: int, loss: int, hours: int, away: int, backup: int }
  def caughtUp: bool = v.own.on and v.own.todo == [] and v.slice == v.last and not(v.fan.behind)
  action init = all {
    vinitWith(Set("A")),
    b' = { msg: 0, st: 0, rss: 0, stop: 0, loss: 0, hours: 0, away: 0, backup: 0 },
  }
  action step = any {
    all { b.msg < 3, nondet tp = Set("A", "B").oneOf() vpublishOn(tp), b' = { ...b, msg: b.msg + 1 } },
    all { vdeliverOld, b' = b },
    all { v.mv < 1, vmove, b' = b },
    all { b.st < 2, nondet t = Set(Set("A"), Set("A", "B")).oneOf() vstate(t), b' = { ...b, st: b.st + 1 } },
    all { vrsDecide, b' = b },
    all { vrsList, b' = b },
    all { b.rss < 1, vrsStop, b' = { ...b, rss: b.rss + 1 } },
    all { vrsClose, b' = b },
    all { vsave, b' = b },
    all { vsliceStep, b' = b },
    all { vfollowStep, b' = b },
    all { vbackStep, b' = b },
    all { b.stop < 1, vstop, b' = { ...b, stop: b.stop + 1 } },
    all { vtakeover, b' = b },
    all { b.loss < 1, v.slice == v.last, vbucketLost, b' = { ...b, loss: b.loss + 1 } },
    all { b.hours < 3, caughtUp, vhours(40), b' = { ...b, hours: b.hours + 1 } },
    all { b.away < 1, vleave, b' = { ...b, away: b.away + 1 } },
    all { vreturn, b' = b },
    all { b.backup < 1, vbackup, b' = { ...b, backup: b.backup + 1 } },
    all { vrestore, b' = b },
  }
  val checks: bool = movedChecks
}

// The hang profiles of module wayAWritten (dispatch://INFRA-9504/comment/8bea9021-2990-48e5-8249-d62f429d187d) by
// wstepHangs: without Dispatch's count of hangs (the latest moment each reaches) and with it (any leak).
module wayAWrittenHangsSim {
  import wayAWritten.*
  action init = winitRule("threeHangs", true)
  action initTwo = winitRule("twoHangs", false)
  action initThree = winitRule("threeHangs", false)
  action initThree480 = winitRule("threeHangs480", false)
  action initRule = winitRule("threeHangs", true)
  action initRule480 = winitRule("threeHangs480", true)
  action initShort = winitRule("hangsShort", true)
  action step = wstepHangs
}
// The same for TLC, which starts from `init`, with wstepHangsTlc: one module for each.
module wayAWrittenTwoTlc {
  import wayAWritten.*
  action init = winitRule("twoHangs", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenThreeTlc {
  import wayAWritten.*
  action init = winitRule("threeHangs", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenThree480Tlc {
  import wayAWritten.*
  action init = winitRule("threeHangs480", false)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenRuleTlc {
  import wayAWritten.*
  action init = winitRule("threeHangs", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenRule480Tlc {
  import wayAWritten.*
  action init = winitRule("threeHangs480", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}
module wayAWrittenShortTlc {
  import wayAWritten.*
  action init = winitRule("hangsShort", true)
  action step = wstepHangsTlc
  val checks: bool = hangChecks
}

// Scripted runs of the hangs in module wayAWritten. The closing is at C. Each case run (`...CaseTest`) passes on the
// form; each fault's run passes on its copy and fails on the form.
module wayAWrittenHangsRuns {
  import wayAWritten.*
  pure val C = 100
  pure val TWOCLOSE = LAST + LISTSTILL + STALE
  action wsame: bool = all { wenv' = wenv, wkeepJudges, wkeepGhost }
  action noticeIf(s: str): bool = if (wenv.rule) notice(s) else wsame
  // Time passes for d s while server s hangs; with the rule, Dispatch sees a hang longer than SHORT in its NOTE + 1st
  // second, and not a shorter one.
  action hangFor(s: str, d: int): bool =
    if (d > unseenLimit) wtick(NOTE + 1).then(noticeIf(s)).then(wtick(d - NOTE - 1)) else wtick(d)
  // The list's leader stands still at the closing for LISTSTILL; it wakes, and the STALE that the wake gives passes.
  action closingHang(p: str, r: bool): bool =
    winitRule(p, r).then(wtick(C)).then(listStill).then(wclose).then(hangFor(LIST, LISTSTILL)).then(listWake)
      .then(wtick(STALE))
  // A first hang at the end of the closing's initial stale window maximizes the old-list window.
  action lateHang(p: str, r: bool): bool =
    winitRule(p, r).then(wtick(C)).then(wclose).then(wtick(STALE)).then(listStill)
      .then(hangFor(LIST, LISTSTILL)).then(listWake).then(wtick(STALE))
  // In the last second of that STALE the leader stands still again for d (budget k), wakes, and STALE passes again.
  action leaderAgain(k: str, d: int): bool = listStillFor(k).then(hangFor(LIST, d)).then(listWake).then(wtick(STALE))
  // r1 signs in on h1, whose clock stepped back, reads the old list and stands still with it.
  action signInOld: bool = connect("r1", "h1", CLOCK).then(readListAs("r1", "public")).then(standStill("r1"))
  // A message is written in r1's connection's last second; r1 comes back and judges it.
  action lastSecond: bool =
    wtick(LIFE + CLOCK + CLOSING - 1).then(wpublish).then(deliver("r1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
  // h1 stands still from r1's connection's last second for hh.
  action hubAtEnd(hh: int): bool = wtick(LIFE + CLOCK + CLOSING - 1).then(hubStill("h1")).then(hangFor("h1", hh))
  // A message is written in the second in which h1 resumes; h1 passes it on, and r1 comes back and judges it.
  action atResume: bool = wpublish.then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))

  // INFRA-7180's order (1): the list's leader stands still at the closing, wakes, stands still again in the last second
  // of its STALE and wakes again; r1 signs in at the end of that STALE; h1 stands still from the connection's last
  // second; r1 judges by the old list a message written as h1 resumes. Without the rule: TWOCLOSE + HOLD (2,079 s;
  // 2,164 s with a hub hang of 480 s), past WAIT. With the rule the WAIT begins again when Dispatch sees h1's hang.
  action orderOne(p: str, r: bool, hh: int): bool =
    closingHang(p, r).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(hubAtEnd(hh)).then(atResume)
  run orderOneCaseTest = orderOne("threeHangs", false, HOLD).expect(not(WrittenSecrecy) and oldLatest == TWOCLOSE + HOLD)
  run orderOne480CaseTest =
    orderOne("threeHangs480", false, HOLDLONG).expect(not(WrittenSecrecy) and oldLatest == TWOCLOSE + HOLDLONG)
  run orderOneRuleCaseTest = orderOne("threeHangs", true, HOLD)
    .expect(WrittenSecrecy and oldLatest == TWOCLOSE + HOLD and wenv.restartAt == C + TWOCLOSE + NOTE + 1)
  run orderOneRule480CaseTest = orderOne("threeHangs480", true, HOLDLONG)
    .expect(WrittenSecrecy and oldLatest == TWOCLOSE + HOLDLONG and wenv.restartAt == C + TWOCLOSE + NOTE + 1)
  // INFRA-7180's order (2): the list's leader stands still at the closing and wakes; r1 signs in at the end of its
  // STALE; h1 stands still from the connection's last second, resumes, and stands still again in that second, before it
  // ends the connection; r1 judges by the old list a message written as h1 resumes again. Without the rule:
  // LAST + 2 HOLD (1,974 s; 2,144 s with hub hangs of 480 s), past WAIT.
  action orderTwo(p: str, r: bool, hh: int): bool =
    closingHang(p, r).then(signInOld).then(hubAtEnd(hh)).then(hubResume("h1")).then(hubStill("h1"))
      .then(hangFor("h1", hh)).then(atResume)
  run orderTwoCaseTest = orderTwo("threeHangs", false, HOLD).expect(not(WrittenSecrecy) and oldLatest == LAST + 2 * HOLD)
  run orderTwo480CaseTest =
    orderTwo("threeHangs480", false, HOLDLONG).expect(not(WrittenSecrecy) and oldLatest == LAST + 2 * HOLDLONG)
  run orderTwoRuleCaseTest = orderTwo("threeHangs", true, HOLD)
    .expect(WrittenSecrecy and oldLatest == LAST + 2 * HOLD and wenv.restartAt == C + LAST + HOLD + NOTE + 1)
  // The leader hangs at the end of the initial stale window, then at the end of each wake's stale window.
  // Two hangs reach 1,704 s; three reach 2,204 s. Only the latter exceed the wait.
  run leaderTwiceCaseTest =
    lateHang("twoHangs", false).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == TWOLAST)
  action leaderThrice(r: bool): bool =
    lateHang("threeHangs", r).then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", LISTSTILL))
      .then(signInOld).then(lastSecond)
  run leaderThriceCaseTest = leaderThrice(false).expect(not(WrittenSecrecy) and oldLatest == THREELAST)
  run leaderThriceRuleCaseTest =
    leaderThrice(true).expect(WrittenSecrecy and oldLatest == THREELAST and wenv.restartAt == C + STALE + 2 * (LISTSTILL + STALE) + NOTE + 1)
  // Two seen long hangs plus two unseen 12-s hangs reach 1,768 s without a restart, leaving 32 s.
  run unseenShortCaseTest =
    lateHang("hangsShort", true).then(leaderAgain("short", SHORT)).then(leaderAgain("short", SHORT))
      .then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == UNSEENLAST and wenv.restartAt == -1 and wenv.hangs == 2)
  // Two seen hangs and two unseen 20-s hangs, each at the leader's last stale second: 1,784 s, leaving 16 s.
  run unseenTwentyCaseTest =
    lateHang("hangsShort20", true).then(leaderAgain("short", 20)).then(leaderAgain("short", 20))
      .then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == 1784 and oldSlack == 16 and wenv.restartAt == -1 and wenv.hangs == 2)

  // Fault "servers-not-hangs": order (1) has hangs of two servers only, so the WAIT does not begin again.
  run serversNotHangsTest = orderOne("threeHangs", true, HOLD).expect(not(WrittenSecrecy))
  // Fault "ongoing-not-counted" (dispatch://INFRA-9504/comment/a0177abf-ca6d-478f-badb-e78179000f50): the list's leader
  // stands still NOTE + 2 s before the closing, and Dispatch sees it before the closing; the count begins while it still
  // hangs, and the fault does not count it. Two more hangs of the leader count two, so the WAIT does not begin again; r1
  // judges by the old list a message written 2,172 s after the closing.
  run ongoingNotCountedTest =
    winitRule("threeHangs", true).then(wtick(C - NOTE - 2)).then(listStill).then(wtick(NOTE + 1)).then(notice(LIST))
      .then(wtick(1)).then(wclose).then(wtick(LISTSTILL - NOTE - 2)).then(listWake).then(wtick(STALE))
      .then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", LISTSTILL)).then(signInOld).then(lastSecond)
      .expect(not(WrittenSecrecy) and oldLatest == THREELAST - STALE - NOTE - 2)
  // With late-note, the third 62-s hang may end unseen: latest 1,786 s, no restart, margin 14 s.
  run lateNoteMarginTest =
    lateHang("threeHangs", true).then(leaderAgain("still", LISTSTILL)).then(leaderAgain("still", 62))
      .then(signInOld).then(lastSecond)
      .expect(WrittenSecrecy and oldLatest == TWOLAST + 62 + STALE and oldSlack == 14 and wenv.restartAt == -1)
}

// Module wayAStays: stays, refusals and gaps in their smallest form (INFRA-8633 v105: round 9's N1 and L9-7, round
// 10's L10-1 and N4; INFRA-7053 point 2, a copy counts only if it was "made in the session's present stay"). Session
// S holds copies of an earlier stay up to K in its mailbox and has moved again: the present stay (stay 2) owes every
// message above its start place SP. Its writer reads the log from SP, keeps the messages to copy in memory, and writes
// each on the condition that the mailbox holds as many entries as it knows. A refused write reads the mailbox and
// takes the refusal floor from the present stay alone: its newest entry that gives one, a copy by its source or a gap
// by its last lost number. A gap with no number gives none, so the floor comes from the newest present-stay copy or
// numbered gap below it (none: no floor); an earlier stay's entry gives only the next write's condition. The subagent
// gap (direct mail before the session's first list) carries no number and sets no floor. Nothing at or below the
// floor is read or written. Within one stay, with copies alone, this is module wayABehind's refusal rule: the floor
// is the newest copy's place (wayABehind's `lastPlace`), every waiting copy at or below it is dropped, and the reader
// reads nothing at or below it; `singleStayCaseStays` repeats wayABehind's `refusedEarlyCaseBehind` here. Other
// writers' entries land at any time: a former owner of the present stay writes its next copy in order or a gap with
// no number, at most twice, and the subagent gap comes once. The writer may stop once; the next owner starts at the
// start place, knowing no entry and no floor. Not modelled: the row (the subagent gap gives it no number), ageing,
// topics. Faults: SF1 "floor-from-earlier-stay" takes the floor from an earlier stay's entry too; SF2
// "subagent-gap-number" gives the subagent gap the number of the present stay's next owed message, which then sets a
// floor.
module wayAStays {
  import waFault.*

  pure val N = 5
  pure val K = 4
  pure val SP = 2
  // A mailbox entry: a copy of message `src`, a gap ("gap", its last lost number in `src`, 0: none) or the subagent
  // gap ("sub"), and the stay that wrote it.
  type MEnt = { kind: str, src: int, stay: int }
  // The writer: the last place it read, the messages to copy, the mailbox entries it knows, and the refusal floor.
  type Wr = { pos: int, buf: List[int], known: int, top: int }
  var mbox: List[MEnt]
  var wr: Wr
  var subbed: bool
  var lates: int
  var stops: int

  pure val FRESH: Wr = { pos: SP, buf: [], known: 0, top: 0 }
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def gives(e: MEnt): bool =
    e.kind == "copy" or (e.kind == "gap" and e.src > 0) or (e.kind == "sub" and FAULT == "subagent-gap-number")
  pure def floorOf(mb: List[MEnt]): int =
    mb.foldl(0, (f, e) => if (gives(e) and (e.stay == 2 or FAULT == "floor-from-earlier-stay")) e.src else f)
  pure def stayCopies(mb: List[MEnt]): Set[int] =
    mb.indices().filter(i => mb[i].kind == "copy" and mb[i].stay == 2).map(i => mb[i].src)
  // A former owner of the present stay copies in order from the start place.
  def nextOwn: int = stayCopies(mbox).fold(SP, (a, x) => max2(a, x)) + 1
  // The present stay's first owed message with no copy yet.
  def nextOwed: int = (SP + 1).to(N).filter(p => not(stayCopies(mbox).contains(p))).fold(N, (a, p) => if (p < a) p else a)

  action initWith(mb: List[MEnt]): bool = all { mbox' = mb, wr' = FRESH, subbed' = false, lates' = 0, stops' = 0 }
  action init = initWith(range(1, K + 1).foldl([], (l, p) => l.append({ kind: "copy", src: p, stay: 1 })))
  action read: bool =
    val p = wr.pos + 1
    all {
      wr.pos < N, wr' = { ...wr, pos: p, buf: if (p > wr.top) wr.buf.append(p) else wr.buf },
      mbox' = mbox, subbed' = subbed, lates' = lates, stops' = stops,
    }
  action writeCopy: bool =
    val p = wr.buf.head()
    val t = max2(wr.top, floorOf(mbox))
    all {
      wr.buf.length() > 0,
      if (mbox.length() == wr.known)
        all { mbox' = mbox.append({ kind: "copy", src: p, stay: 2 }), wr' = { ...wr, buf: wr.buf.tail(), known: wr.known + 1 } }
      else all { mbox' = mbox, wr' = { ...wr, known: mbox.length(), top: t, buf: wr.buf.select(x => x > t) } },
      subbed' = subbed, lates' = lates, stops' = stops,
    }
  action restart: bool = all { stops < 1, stops' = stops + 1, wr' = FRESH, mbox' = mbox, subbed' = subbed, lates' = lates }
  action lateCopy: bool = all {
    lates < 2, nextOwn <= N, mbox' = mbox.append({ kind: "copy", src: nextOwn, stay: 2 }), lates' = lates + 1,
    wr' = wr, subbed' = subbed, stops' = stops,
  }
  action lateGap: bool = all {
    lates < 2, mbox' = mbox.append({ kind: "gap", src: 0, stay: 2 }), lates' = lates + 1, wr' = wr, subbed' = subbed,
    stops' = stops,
  }
  action subGap: bool = all {
    not(subbed), subbed' = true,
    mbox' = mbox.append({ kind: "sub", src: if (FAULT == "subagent-gap-number") nextOwed else 0, stay: 2 }),
    wr' = wr, lates' = lates, stops' = stops,
  }
  action step = any { read, writeCopy, restart, lateCopy, lateGap, subGap }

  // INFRA-7053 point 2: each message that the present stay owes and that its writer has passed is copied in the
  // present stay, or waits in the writer's memory.
  val BehindNoLossInStay: bool =
    (SP + 1).to(N).forall(p => p > wr.pos or wr.buf.indices().exists(i => wr.buf[i] == p) or stayCopies(mbox).contains(p))
}

// Scripted runs of module wayAStays. Each case run (`...CaseStays`) passes on the form; each fault's run
// (`...FaultStays`) passes on its copy and fails on the form.
module wayAStaysRuns {
  import wayAStays.*

  // The first write (3) is refused on the earlier stay's copy of 4, which gives only the condition; 3 lands. The
  // subagent gap comes, and the write of 4 is refused on it: the floor comes from the present stay's copy of 3 below
  // it; 4 lands. A former owner's gap with no number lands, and the write of 5 is refused on it: the floor is 4; 5
  // lands.
  action staysRun: bool = init.then(read).then(read).then(writeCopy).then(writeCopy)
    .then(subGap).then(writeCopy).then(writeCopy).then(lateGap).then(read).then(writeCopy).then(writeCopy)
  run staysCaseStays = staysRun.expect(BehindNoLossInStay and stayCopies(mbox) == Set(3, 4, 5) and wr.top == 4)
  // wayABehind's `refusedEarlyCaseBehind` in a single stay, with no earlier stay's entry: copies 3 and 4 land; the
  // writer stops; the next owner reads 3 alone, is refused on the mailbox's two copies, and reads 4 after, which is not
  // above the floor. Nothing is written twice, and nothing waits.
  run singleStayCaseStays = initWith([]).then(read).then(writeCopy).then(read).then(writeCopy).then(restart)
    .then(read).then(writeCopy).then(read)
    .expect(BehindNoLossInStay and mbox == [{ kind: "copy", src: 3, stay: 2 }, { kind: "copy", src: 4, stay: 2 }]
      and wr.buf == [] and wr.top == 4)
  // Fault SF1: the first refusal takes the floor 4 from the earlier stay's copy, and 3 and 4 are never copied.
  run floorFromEarlierStayFaultStays = init.then(read).then(read).then(writeCopy).expect(not(BehindNoLossInStay))
  // Fault SF2: the subagent gap names 4, the present stay's next owed message; the refusal on it takes the floor 4,
  // and 4 is never copied.
  run subagentGapNumberFaultStays = init.then(read).then(read).then(writeCopy).then(writeCopy).then(subGap)
    .then(writeCopy).expect(not(BehindNoLossInStay))
}

// Module wayARecovery: a recovery of the log with lists and marks (INFRA-8633 v105: round 9's H9-1, round 10's H10-1,
// H10-2, N1 and N3; INFRA-7053 v120, "a number counts only together with the log's identity"). Two sessions: U,
// unmarked, whose copies the slice makes, and M, marked (behind), whose copies the pass makes from its mark's owed
// position. Topic T, and each session's direct name as a topic (dU, dM). The log before the recovery (identity 1):
//   1 direct mail to U                      5 U's list {T, dU}
//   2 M's list {T, dM}: the stay's first    6 M's list {dM}
//     list, counting from the move's start  7 U's list {dU}
//     (0)                                   8 M's renewal of list 6, counting from its first writing (6)
//   3 U's list {dU}: a new session's first list, counting from its first direct mail (1)
//   4 a T message
// U's row names 7 and 5, M's names 8 and 6, and M's mark owes from 8 with list 8. Fan-out had copied 1 to U and 4 to
// M. The recovery gives the log identity 2 and keeps entries 1 to THROUGH (6): 7 and 8 are lost, and the numbers from
// 7 are given again. The mailboxes lose every copy above the resume point R (3), which lies below U's two list
// changes (5 and 7). Then: the place write at R, after which the slice notes U if its row names an entry above the
// place, and before it routes the message at p resolves U's list at p, while the followers answer `withheld` for U
// (H10-2); the pass copies M's mail from the mark's effective owed position (N3: the stored one where the ancestry rule
// holds and it lies at or below R, else R); a T message can come at a reused number; the read service writes back
// each session's newest lost entry, in the order of their first writings; one takeover after the place write drops
// what the owner held in memory and reads the rows and the mark again.
// The position rule (H9-1, H10-1, N1): the list at p is the newest applicable entry, among the row's two entries (and
// the mark's list, for the pass) and the session's entries that stand in the log, whose counting position is at or
// below p. An entry under identity 1 applies only through the ancestry bound, its number at or below THROUGH. A
// renewal counts from its first writing, and a written-back list from its new number (spec v108: the library sends
// it again with first_write); the stay's first list counts from the move's start, a new session's first list from
// its first direct mail, any other entry from its own number. A message's
// ghost `to` names the sessions whose list at its place follows its topic, by the rule on the entries that stand in
// the log when it is written. A second start (`initAged`) has the log begin at 2, after U's list first written at 1
// has ended by age, with U's renewal of it at 3 and a T message at 2 between them; no recovery follows it. Not
// modelled: other topics and sessions, the mark's rewrite by the pass, ageing as a step.
// Faults: RC1 "plain-number" lets an identity-1 entry apply by its plain number; RC2 "eager-cap-list" has the
// recovery's cap write the mark's stored list with the owed position, as if current; RC3
// "answer-from-unresolved-list" has the followers answer with the row's list while U's list is unresolved; RC4
// "renewal-by-own-number" counts a renewal from its own number instead of its first writing.
module wayARecovery {
  import waFault.*

  pure val THROUGH = 6
  pure val R = 3
  // `ren`: a renewal (written again for its age), also when it is written back.
  type Ent = { kind: str, sess: str, tps: Set[str], lid: int, cnt: int, first: int, ren: bool, to: Set[str] }
  // A list entry as a row, the mark or the owner's memory names it: its own number and identity, its counting
  // position, its first writing and its topics.
  type Ref = { num: int, lid: int, cnt: int, first: int, ren: bool, tps: Set[str] }
  type Row = { newest: Ref, prev: Ref }
  type MarkM = { owed: int, olid: int, lst: Ref }
  type RS = {
    log: int -> Ent, lo: int, last: int, lid: int, recovered: bool, // `lo`: the log's first number
    prep: bool,                   // the recovery's place write is still to come
    rows: str -> Row, mark: MarkM,
    mbox: str -> Set[(int, int)], // (identity, number) of each copy's message
    sl: int,                      // the slice's place
    noted: Set[str],              // sessions whose list the slice resolves before each message (H10-2)
    heldAt: str -> int,           // the place at which the owner holds the session's resolved list (0: none)
    pp: int,                      // the pass's place for M
    pubs: int, wb: bool, tk: int,
    ans: (str, str, bool),        // the followers' last answer: session, answer, whether its list was unresolved
    picks: Set[(int, Ref)],       // ghost: each list that a reader took, with the log's identity then
  }
  var x: RS

  pure val NOREF: Ref = { num: 0, lid: 0, cnt: 0, first: 0, ren: false, tps: Set() }
  pure def lent(s: str, tps: Set[str], cnt: int, first: int): Ent =
    { kind: "list", sess: s, tps: tps, lid: 1, cnt: cnt, first: first, ren: false, to: Set() }
  pure def ment(tp: str, p: int, owed: Set[str]): Ent =
    { kind: "msg", sess: "", tps: Set(tp), lid: 1, cnt: p, first: p, ren: false, to: owed }
  pure val LOG0: int -> Ent = Map(
    1 -> ment("dU", 1, Set("U")), 2 -> lent("M", Set("T", "dM"), 0, 2), 3 -> lent("U", Set("dU"), 1, 3),
    4 -> ment("T", 4, Set("M")), 5 -> lent("U", Set("T", "dU"), 5, 5), 6 -> lent("M", Set("dM"), 6, 6),
    7 -> lent("U", Set("dU"), 7, 7), 8 -> { ...lent("M", Set("dM"), 6, 6), ren: true })
  pure val LOGAGED: int -> Ent = Map(
    2 -> ment("T", 2, Set("U")), 3 -> { ...lent("U", Set("T", "dU"), 1, 1), ren: true }, 4 -> lent("M", Set("dM"), 4, 4))
  pure def refIn(l: int -> Ent, p: int): Ref =
    { num: p, lid: l.get(p).lid, cnt: l.get(p).cnt, first: l.get(p).first, ren: l.get(p).ren, tps: l.get(p).tps }
  pure def ord(r: Ref): int = r.lid * 100 + r.num
  pure def ancestry(r: Ref, cur: int): bool = r.lid == cur or (r.lid == 1 and r.num <= THROUGH)
  pure def standingIn(l: int -> Ent, lo: int, n: int, s: str): Set[Ref] =
    lo.to(n).filter(p => l.get(p).kind == "list" and l.get(p).sess == s).map(p => refIn(l, p))
  pure def newestOf(rs: Set[Ref]): Ref = rs.fold(NOREF, (a, r) => if (ord(r) > ord(a)) r else a)
  // The ghost's rule, on the entries that stand in the log alone.
  pure def owedSet(l: int -> Ent, lo: int, n: int, tp: str, p: int): Set[str] =
    Set("U", "M").filter(s => newestOf(standingIn(l, lo, n, s).filter(r => r.cnt <= p)).tps.contains(tp))
  pure def applies(y: RS, r: Ref): bool = r.num > 0 and (ancestry(r, y.lid) or FAULT == "plain-number")
  pure def candidates(y: RS, s: str): Set[Ref] =
    Set(y.rows.get(s).newest, y.rows.get(s).prev).union(if (s == "M") Set(y.mark.lst) else Set())
  pure def countsFrom(r: Ref): int = if (r.ren and FAULT == "renewal-by-own-number") r.num else r.cnt
  pure def listAt(y: RS, s: str, p: int): Ref = newestOf(candidates(y, s).union(standingIn(y.log, y.lo, y.last, s))
    .filter(r => applies(y, r) and countsFrom(r) <= p))
  pure def effOwed(m: MarkM, cur: int): int =
    if (ancestry({ ...NOREF, num: m.owed, lid: m.olid }, cur) and m.owed <= R) m.owed else R
  pure def notedOf(y: RS): Set[str] =
    val r = y.rows.get("U").newest
    if ((r.lid < y.lid and r.num > R) or (r.lid == y.lid and r.num > y.sl)) Set("U") else Set()
  pure def wbOne(y: RS, s: str): RS =
    val r = y.rows.get(s).newest
    val n = y.last + 1
    { ...y, last: n, log: y.log.put(n, { kind: "list", sess: s, tps: r.tps, lid: y.lid, first: r.first, ren: r.ren,
      cnt: n, to: Set() }) }

  action initMain = x' = {
    log: LOG0, lo: 1, last: 8, lid: 1, recovered: false, prep: false,
    rows: Map("U" -> { newest: refIn(LOG0, 7), prev: refIn(LOG0, 5) }, "M" -> { newest: refIn(LOG0, 8), prev: refIn(LOG0, 6) }),
    mark: { owed: 8, olid: 1, lst: refIn(LOG0, 8) },
    mbox: Map("U" -> Set((1, 1)), "M" -> Set((1, 4))), sl: 8, noted: Set(), heldAt: Map("U" -> 0, "M" -> 0), pp: 8,
    pubs: 0, wb: false, tk: 0, ans: ("", "none", false), picks: Set(),
  }
  action initAged = x' = {
    log: LOGAGED, lo: 2, last: 4, lid: 1, recovered: false, prep: false,
    rows: Map("U" -> { newest: refIn(LOGAGED, 3), prev: NOREF }, "M" -> { newest: refIn(LOGAGED, 4), prev: NOREF }),
    mark: { owed: 4, olid: 1, lst: refIn(LOGAGED, 4) },
    mbox: Map("U" -> Set(), "M" -> Set()), sl: 1, noted: Set(), heldAt: Map("U" -> 0, "M" -> 0), pp: 4,
    pubs: 0, wb: false, tk: 0, ans: ("", "none", false), picks: Set(),
  }
  action init = any { initMain, initAged }
  action recover: bool =
    val eager = FAULT == "eager-cap-list"
    all {
      not(x.recovered), x.lo == 1,
      x' = { ...x, recovered: true, prep: true, lid: 2, log: x.lo.to(THROUGH).mapBy(p => x.log.get(p)), last: THROUGH,
        mbox: x.mbox.keys().mapBy(s => x.mbox.get(s).filter(c => c._2 <= R)),
        mark: if (eager) { owed: R, olid: 2, lst: { ...x.mark.lst, lid: 2, cnt: 0 } } else x.mark,
        pp: if (eager) R else effOwed(x.mark, 2), noted: Set(), heldAt: Map("U" -> 0, "M" -> 0) },
    }
  action placeWrite: bool = all { x.prep, x' = { ...x, prep: false, sl: R, noted: notedOf({ ...x, sl: R }) } }
  action takeover: bool = all {
    x.recovered, not(x.prep), x.tk < 1,
    x' = { ...x, tk: x.tk + 1, noted: notedOf(x), heldAt: Map("U" -> 0, "M" -> 0), pp: effOwed(x.mark, x.lid) },
  }
  action publish: bool =
    val n = x.last + 1
    all {
      x.recovered, x.pubs < 1,
      x' = { ...x, pubs: x.pubs + 1, last: n,
        log: x.log.put(n, { ...ment("T", n, owedSet(x.log, x.lo, x.last, "T", n)), lid: x.lid }) },
    }
  action writeBack: bool =
    val lost = Set("M", "U").filter(s => x.rows.get(s).newest.lid < x.lid and x.rows.get(s).newest.num > THROUGH)
    val order = if (x.rows.get("M").newest.first <= x.rows.get("U").newest.first) ["M", "U"] else ["U", "M"]
    all { x.recovered, not(x.wb), x' = order.select(s => lost.contains(s)).foldl({ ...x, wb: true }, (y, s) => wbOne(y, s)) }
  action resolve: bool =
    val q = x.sl + 1
    all {
      x.recovered, not(x.prep), q <= x.last, x.noted.contains("U"), x.heldAt.get("U") != q,
      x' = { ...x, heldAt: x.heldAt.set("U", q), picks: x.picks.union(Set((x.lid, listAt(x, "U", q)))) },
    }
  action sliceStep: bool =
    val q = x.sl + 1
    val e = x.log.get(q)
    val r = listAt(x, "U", q)
    val passes = e.kind == "list" and e.sess == "U" and ord(refIn(x.log, q)) > ord(x.rows.get("U").newest)
    all {
      not(x.prep), q <= x.last, not(x.noted.contains("U")) or x.heldAt.get("U") == q,
      x' = { ...x, sl: q,
        mbox: if (e.kind == "msg" and e.tps.subseteq(r.tps)) x.mbox.set("U", x.mbox.get("U").union(Set((e.lid, q)))) else x.mbox,
        rows: if (passes) x.rows.set("U", { newest: refIn(x.log, q), prev: x.rows.get("U").newest }) else x.rows,
        noted: if (passes) x.noted.exclude(Set("U")) else x.noted,
        picks: x.picks.union(Set((x.lid, r))) },
    }
  action passStep: bool =
    val q = x.pp + 1
    val e = x.log.get(q)
    val r = listAt(x, "M", q)
    all {
      not(x.prep), q <= x.last,
      x' = { ...x, pp: q,
        mbox: if (e.kind == "msg" and e.tps.subseteq(r.tps)) x.mbox.set("M", x.mbox.get("M").union(Set((e.lid, q)))) else x.mbox,
        picks: x.picks.union(Set((x.lid, r))) },
    }
  action answer: bool =
    val open = x.noted.contains("U") and x.heldAt.get("U") != x.sl + 1
    x' = { ...x, ans: ("U", if (open and FAULT != "answer-from-unresolved-list") "withheld" else "list", open) }
  action step = any { recover, placeWrite, takeover, publish, writeBack, resolve, sliceStep, passStep, answer }

  def passedBy(s: str): int = if (s == "M") x.pp else if (x.prep) R else x.sl
  // R1: each message reaches every mailbox that the session's list at its place requires, once its reader has
  // passed it.
  val RecOwedCopied: bool = x.lo.to(x.last).forall(p => x.log.get(p).kind != "msg" or
    x.log.get(p).to.forall(s => p > passedBy(s) or x.mbox.get(s).contains((x.log.get(p).lid, p))))
  // R1: a list applies from its own place; no copy is made that the session's list at the message's place does not
  // ask for.
  val RecNoUnaskedCopy: bool = Set("U", "M").forall(s => x.mbox.get(s).forall(c =>
    not(c._2 >= x.lo and c._2 <= x.last and x.log.get(c._2).lid == c._1 and x.log.get(c._2).kind == "msg")
      or x.log.get(c._2).to.contains(s)))
  // INFRA-7053 v120: a number counts only together with the log's identity.
  val RecListApplies: bool = x.picks.forall(pk => pk._2.num == 0 or ancestry(pk._2, pk._1))
  // H10-2: while U's list at the place is unresolved, the followers answer `withheld`.
  val RecWithheld: bool = not(x.ans._3) or x.ans._2 == "withheld"
  val recChecks: bool = RecOwedCopied and RecNoUnaskedCopy and RecListApplies and RecWithheld
}

// Scripted runs of module wayARecovery. The case runs (`...CaseRec`) pass on the form; each fault's run (`...FaultRec`)
// passes on its copy and fails on the form.
module wayARecoveryRuns {
  import wayARecovery.*

  // The recovery, the place write at 3, and a takeover before the slice passes U's list 5.
  action recovered: bool = initMain.then(recover).then(placeWrite).then(takeover)
  run withheldCaseRec = recovered.then(answer).expect(recChecks and x.ans == ("U", "withheld", true))
  // Fault RC3: before U's walk resolves, the followers answer with the row's list.
  run answerFromUnresolvedListFaultRec = recovered.then(answer).expect(not(RecWithheld))
  // The slice resolves U's list at each place: 3 at 4 (no copy of 4), 5 at 5 and 6. The pass copies 4 for M by list
  // 2, which counts from the move's start. A T message comes at the reused number 7: U's row names the lost list 7
  // under identity 1, which does not apply, so list 5 does, and U gets 7. The read service writes back M's renewal
  // (8) and U's list (9), each counting from its new number; the slice passes 9, U's newest entry, and U leaves the
  // noted set.
  action routed: bool = recovered.then(answer).then(resolve).then(answer).then(sliceStep)
    .then(resolve).then(sliceStep).then(resolve).then(sliceStep)
    .then(passStep).then(passStep).then(passStep)
    .then(publish).then(resolve).then(sliceStep).then(passStep)
    .then(writeBack).then(resolve).then(sliceStep).then(resolve).then(sliceStep)
  run recoveryCaseRec = routed.expect(recChecks and x.mbox.get("U") == Set((1, 1), (2, 7)) and x.mbox.get("M") == Set((1, 4))
    and x.noted == Set() and x.log.get(8).cnt == 8 and x.log.get(9).cnt == 9 and x.ans == ("U", "list", false))
  // Fault RC1: at 7 the lost list 7 applies by its plain number, and U gets no copy of 7.
  run plainNumberFaultRec = recovered.then(resolve).then(sliceStep).then(resolve).then(sliceStep).then(resolve)
    .then(sliceStep).then(publish).then(resolve).then(sliceStep).expect(not(RecListApplies) and not(RecOwedCopied))
  // Fault RC2: the cap writes M's stored list {dM} with the owed position, as current; the pass takes it at 4, and M
  // gets no copy of 4.
  run eagerCapListFaultRec = initMain.then(recover).then(placeWrite).then(passStep).expect(not(RecOwedCopied))
  // U's renewal at 3 counts from its first writing (1), whose entry has ended by age: the T message at 2 lies after
  // it, and U gets 2. Fault RC4 counts the renewal from 3: no list of U applies at 2, and U gets no copy of 2.
  run agedRenewalCaseRec = initAged.then(sliceStep).expect(recChecks and x.mbox.get("U") == Set((1, 2)))
  run renewalByOwnNumberFaultRec = initAged.then(sliceStep).expect(not(RecOwedCopied))
}
