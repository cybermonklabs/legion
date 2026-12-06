/** The review corpus's words (`e2e/review-seed.ts#seedReviewRoutes`): its decision, its
 *  requirements, the work it adds and the priorities over it, in a module that loads no
 *  Playwright. The seed writes them, and the stubbed layout families' entries
 *  (`e2e/stub/answers/inventory/`) answer what the server stores of them, so the value test,
 *  which loads those entries without Playwright (plan D1), reads the words the seed wrote. */
import type { IssueStatus } from "@legion/contracts/dispatch-tools";

/** The decision a `decision` block of the issue records, which the Decisions tab lists under the
 *  reader's review and the Spec tab draws beside the block it shaped. */
export const DECISION = "Seed one corpus for both review layers";
export const REASON = "Chosen so a scan and a shot read the same page.";

/** The person `/people/:login` is opened on: the login `seedWorkspace()` makes every human
 *  write of this corpus as (`e2e/workspace.ts`'s `alice`, which is also `e2e/api.ts`'s default
 *  author), and the login both layers sign in as (`withAlice`, `e2e/users.ts`). Her page is
 *  therefore the comments she wrote here, drawn as rows rather than as the empty state. */
export const PERSON = "alice";

/** A `serves` pointer is refused unless it names a `requirement` block that exists, and
 *  `seedWorkspace`'s spec carries none. Rather than edit `e2e/workspace.ts`, whose spec every
 *  other spec of the suite reads, the requirements live in a document of this seed's own, which
 *  is also the second, non-primary issue artifact the `issue-artifact` row opens: one document
 *  serves both needs, and the issue keeps the one spec `seedWorkspace` wrote. A pointer may name
 *  a block of another document of the same issue's tree, which is what these two are. */
export const REQUIREMENTS = `# What the review layers open

:::requirement{#r1}
Every route of the router is reviewed, or excluded with a reason.
:::

:::requirement{#r2}
A page is read once it is drawn, never as a loading skeleton.
:::
`;

/** A session of the corpus's registry (`reviewSessions`) that holds work here: three of the four
 *  workspace sessions that stay live however long a run takes, and the two claim holders beside
 *  them (`claimHolderSessions`), one named by a title led by an emoji and one by its bare id. The
 *  Observer holds none, so the Agents page keeps one session under Idle, which a claim would move
 *  under Active; nor does the Archivist, since its claim, as it goes quiet, would read as free on
 *  a later run. */
export type Holder = "planner" | "tester" | "reviewer" | "cacheWarm" | "untitled";

/** One issue this corpus adds to `seedWorkspace`'s: its project and title, the status it stands
 *  in, the priority whose work it is by that priority's place in `priorities` (from 0), or none,
 *  and the session that claimed it, where one did. */
export interface Work {
  readonly project: "CORE" | "OPS";
  readonly title: string;
  readonly status: Exclude<IssueStatus, "done">;
  readonly under: number | null;
  readonly holder?: Holder;
}

/** The work this corpus adds beside `seedWorkspace`'s issues, in the order it is created, shaped
 *  as production's is: issue titles there run from 67 to 194 characters, about 120 at the
 *  median, with a few of up to 1,000, and most of the work in flight is held by a session (38 of
 *  the 59 issues active under no priority). The text is invented and names no one real.
 *
 *  - Active under no priority: five, beside the broadcast issue `seedWorkspace` writes (whose
 *    row the `priorities-in-flight` route waits for), with titles of 120 to 190 characters and
 *    one of 756, each held by a session: one by each of the three workspace sessions that hold
 *    work and one by each claim holder (`Holder`), so that tab lists six rows, five of them
 *    claimed.
 *  - The first priority's work: eleven, beside the workflow issue, its child and the folds
 *    issue `seedWorkspace` writes, with titles of 85 to 190 characters and one of 736, in every
 *    open status, and three held by sessions, so its own page lists fourteen rows. One of the
 *    eleven stands in the icebox.
 *  - The rest of the order's work: one or two under each of the other priorities, so every row
 *    of the Priorities tab counts some, and several count two or more of a kind. One stands in
 *    the backlog, held by the claim holder whose title is led by an emoji, so the tab of priority
 *    work in backlog or icebox lists three rows with the folds issue and the icebox one, one of
 *    them claimed.
 *
 *  The two longest are created last, so every issue before them keeps the key it had before
 *  them, which the priorities' descriptions name. */
export const WORK = {
  composerOrder: {
    holder: "planner",
    project: "CORE",
    status: "in_progress",
    title:
      "The broadcast composer keeps each recipient's place in the send order when the list it " +
      "was picked from refreshes under the sender",
    under: null,
  },
  tokenRotation: {
    holder: "tester",
    project: "OPS",
    status: "testing",
    title:
      "Rotating the agent token on a build host restarts no session that holds a claim, and a " +
      "session that loses its connection during the rotation reconnects on its own",
    under: null,
  },
  railCount: {
    holder: "reviewer",
    project: "CORE",
    status: "needs_review",
    title:
      "The Inbox count on the rail settles within a second of a reply being read on another " +
      "device, and never counts one reply twice while the read that clears it is still in " +
      "flight on a slow link",
    under: null,
  },
  heartbeats: {
    holder: "untitled",
    project: "OPS",
    status: "retro",
    title:
      "A machine that misses three heartbeats in a row is listed as unresponsive rather than " +
      "gone, with the moment it was last seen and the issue it was working on then",
    under: null,
  },
  runOnPush: {
    holder: "reviewer",
    project: "CORE",
    status: "in_progress",
    title:
      "Each change starts its verification run the moment it is pushed, before any reviewer is " +
      "asked to read it",
    under: 0,
  },
  runRecord: {
    holder: "planner",
    project: "CORE",
    status: "in_progress",
    title:
      "The record a verification run leaves beside a change names the commit it read, the " +
      "command it ran and the line of the change each failed check points at",
    under: 0,
  },
  reviewerSees: {
    project: "CORE",
    status: "testing",
    title:
      "A reviewer opening a change sees whether its checks ran, passed and read its newest " +
      "commit, without opening a log",
    under: 0,
  },
  queueHolds: {
    holder: "tester",
    project: "OPS",
    status: "needs_review",
    title:
      "The review queue holds back a change whose checks have not finished, and lets it through " +
      "the moment they all pass",
    under: 0,
  },
  readPast: {
    project: "CORE",
    status: "todo",
    title:
      "A check that failed on a change that is right can be read past with a reason, and the " +
      "reason stays beside that check for the next reader of the same change",
    under: 0,
  },
  retireSweep: {
    project: "OPS",
    status: "todo",
    title:
      "Retire the nightly verification sweep once every change runs its own checks before review",
    under: 0,
  },
  forcePush: {
    project: "CORE",
    status: "triage",
    title:
      "The verification record of a change survives a force-push, and says which of its results " +
      "were read from a commit that is no longer the head of the change",
    under: 0,
  },
  touchedRows: {
    project: "CORE",
    status: "retro",
    title:
      "The browser suite runs only the rows that read the pages a change touches, and says which " +
      "rows it left out and why",
    under: 0,
  },
  runResumes: {
    project: "OPS",
    status: "in_progress",
    title:
      "A verification run still going when its build host is replaced resumes on the next host " +
      "from the last check it finished, rather than starting again from the first check on an " +
      "empty host",
    under: 0,
  },
  recordInMargin: {
    project: "CORE",
    status: "icebox",
    title:
      "Show a change's verification record in the margin of its pull request, beside the lines " +
      "each of its checks read",
    under: 0,
  },
  docsCommands: {
    project: "OPS",
    status: "todo",
    title: "The docs build fails when a page names a command the command-line tool no longer has",
    under: 1,
  },
  releaseCompare: {
    project: "OPS",
    status: "in_progress",
    title:
      "The release run compares its checks with the last release's and stops on any reading " +
      "that moved past its threshold",
    under: 2,
  },
  releaseStopped: {
    project: "OPS",
    status: "testing",
    title:
      "A release that stopped says which reading it missed, on the release's own page, in one line",
    under: 2,
  },
  notesLine: {
    project: "CORE",
    status: "needs_review",
    title: "Each change carries a line for the release notes, or says why its readers need none",
    under: 3,
  },
  buildProgress: {
    project: "OPS",
    status: "in_progress",
    title: "A build writes what it has done so far where the next host can read it",
    under: 4,
  },
  drainWaits: {
    project: "OPS",
    status: "todo",
    title:
      "The drain of a host waits for its builds to write their progress before the host is returned",
    under: 4,
  },
  oneRecord: {
    project: "CORE",
    status: "in_progress",
    title:
      "Every check writes its result to the one record a change keeps, with the commit it read",
    under: 5,
  },
  foldReports: {
    holder: "cacheWarm",
    project: "CORE",
    status: "backlog",
    title:
      "Fold the unit suites' and the browser suites' reports into the one record a change keeps, " +
      "and retire the two pages that drew them",
    under: 5,
  },
  searchMisses: {
    project: "CORE",
    status: "todo",
    title:
      "The hundred searches that opened no page last month each open the page that answers them",
    under: 6,
  },
  flakyList: {
    project: "CORE",
    status: "in_progress",
    title:
      "The suites record which rows failed on which commit, and list a row that failed and then " +
      "passed on one commit as flaky",
    under: 7,
  },
  flakyWeekly: {
    project: "CORE",
    status: "retro",
    title:
      "The weekly read of the flaky list fixes the row at its top and writes down what made it flaky",
    under: 7,
  },
  patchRun: {
    project: "OPS",
    status: "testing",
    title:
      "A patch run builds an image the day a security patch is released and replaces the hosts " +
      "one at a time",
    under: 8,
  },
  setupCommand: {
    project: "CORE",
    status: "todo",
    title:
      "The one command that starts the stack on a new machine loads the sample data and opens " +
      "the tour",
    under: 9,
  },
  costPage: {
    project: "OPS",
    status: "in_progress",
    title:
      "A daily page shows what the build fleet and the checks spent on each merged change, beside " +
      "the week before",
    under: 10,
  },
  typedKept: {
    project: "CORE",
    status: "needs_review",
    title:
      "What a person types into a session is kept where the next host can read it, as they type it",
    under: 11,
  },
  loadRun: {
    project: "OPS",
    status: "triage",
    title:
      "A load run opens each page the way a reader does at ten times today's traffic and lists " +
      "the pages slower than a second",
    under: 12,
  },
  handOver: {
    holder: "cacheWarm",
    project: "OPS",
    status: "in_progress",
    title:
      "A build host drained for replacement while a verification run still holds it waits for " +
      "the run to write the last check it finished, then hands the run to the next host with its " +
      "record, its cache key and the list of checks it has still to run, and the next host picks " +
      "the run up from that list rather than from the first check; the run's own page says which " +
      "host read which checks, how long the hand-over took and whether any check was read twice, " +
      "a run that could not be handed over says why in one line at the top of that page, beside a " +
      "link to the drained host's own log, and the fleet's dashboard counts the runs handed over " +
      "each day beside the runs that started again from nothing, so the people who replace hosts " +
      "can see what a replacement still costs",
    under: null,
  },
  runSummary: {
    project: "OPS",
    status: "testing",
    title:
      "A change opened for review shows, above its first line, one summary of every check its " +
      "verification run made: which checks passed, which failed and on which line of the change, " +
      "which were read past and the reason a person gave for each, which were read from a commit " +
      "that is no longer the head of the change, and how long the whole run took against the " +
      "median of the last week's runs; a reviewer who opens the summary reaches each check's own " +
      "record in one click, a reviewer who does not still sees in its first line whether the " +
      "change is ready to read, and a change whose run is still going says which check it is on " +
      "and how many are left, rather than drawing an empty box that a reviewer could take for a " +
      "run that found nothing to say",
    under: 0,
  },
} satisfies Record<string, Work>;

export type WorkName = keyof typeof WORK;

/** The priorities this corpus writes, in the order they are written, which is the one order: a
 *  priority takes the last place of it as it is written (`POST /api/v1/priorities`). They are
 *  shaped as production's thirteen are, so the shots read the pages a reader reads there: titles
 *  of 12 to 94 characters, a mix of short and long; owners of 5 to 43 characters, a person's
 *  login, a controller, a list of controllers and "None named"; and a description on every one,
 *  of 400 to 1,900 characters, some of several paragraphs. Four name an issue of `WORK` by its
 *  Dispatch reference in their first line, by `keys`, and three open on a short line with more
 *  paragraphs after it, as production's do: the Priorities tab's closed rows read each as its
 *  start, the paragraphs run together and the reference read as its short form. The text is
 *  invented and names no one real. The Priorities tab lists all of them, the tab of priority
 *  work in backlog or icebox names the first after its chip, and the first's own page is the
 *  `priority` route.
 *
 *  The first is the one `/priorities/:id` opens. It is written as the signed-in person rather
 *  than over the agent bearer, as every one is, because the margin of that page draws who wrote
 *  the priority and a bearer would name a session there instead. Its description holds a link,
 *  so the accessibility pass reads a link inside the rendered description a writer may open into
 *  its editor: a control wrapping that text would put the link inside it (axe's
 *  `nested-interactive`). It names no issue by reference, which that page would draw as a chip
 *  whose title arrives after the page has drawn. */
export const priorities = (keys: Readonly<Record<WorkName, string>>) =>
  [
    {
      description:
        "Every change that reaches the build fleet is verified before a person is asked to read " +
        "it, so a reviewer opens work that already builds, passes its checks and says what it " +
        "proves.\n\n" +
        "The work under it is the verification run each change starts, the record it leaves " +
        "beside the change, and the pages both review layers read, from " +
        "[the priorities page](/priorities). It is finished when no reviewer reads a change whose " +
        "checks have not run, and when a check that failed says which line of the change it read.",
      owner: "Verify's, Fleet's and Release's controllers",
      title: "Every change that reaches the build fleet is verified before a person reads it",
    },
    {
      description:
        "The docs site says what the product does today, in the words a new reader looks for. " +
        "Each page names the version it was checked against, and a page nobody has checked in a " +
        "quarter says so at its top rather than reading as current. The work is a pass over every " +
        "page, a check that fails the docs build when a page names a command that no longer " +
        "exists, and a short list of the pages readers open most, which are read first.",
      owner: "alice",
      title: "Docs refresh",
    },
    {
      description:
        `A release leaves the build fleet when its checks are green, as dispatch://${keys.releaseCompare} ` +
        "begins to make it, and nobody waits on a person to press a button for it.\n\n" +
        "Today a release waits for someone to read the run, compare it with the last one and " +
        "start the rollout by hand. Most of that reading is the same every time: the same checks, " +
        "the same thresholds, the same three dashboards. The work under this priority writes " +
        "those readings down as checks the release run makes itself, so a release that meets " +
        "them goes out and one that misses them stops and says which reading it missed.\n\n" +
        "It is not finished while any release needs a person to start it. It is finished when the " +
        "last ten releases went out on their own, and the ones that stopped stopped for a reason " +
        "a person agreed with on reading it. A release that stopped is started again by the " +
        "change that fixes what it missed, never by a person pressing the button anyway, so the " +
        "readings stay the only way out of the fleet.",
      owner: "The platform controller",
      title:
        "A release leaves the build fleet on its own once its checks pass, and nobody waits to start it",
    },
    {
      description:
        "The release notes are written as the work lands rather than on the day of the release. " +
        "Each change that a reader of the notes would notice carries a line for them, written by " +
        "whoever made the change, in the words a reader uses. The release gathers those lines, " +
        "orders them by what a reader does first, and leaves out what no reader sees.\n\n" +
        "It is finished when a release's notes are ready the moment its run is green, and nobody " +
        "spends the release day reading a month of changes to find out what went into it. A " +
        "change with no line for its readers says why it needs none.",
      owner: "None named",
      title: "Release notes",
    },
    {
      description:
        `The first step is dispatch://${keys.buildProgress}. The build fleet runs on hosts that ` +
        "are replaced as a matter of course: an image is " +
        "built, a host takes it, and the host before it is drained and returned. Today a host " +
        "that is drained in the middle of a build loses the build, and the build starts again " +
        "from the beginning on another host.\n\n" +
        "The work under this priority makes a build survive its host. A build writes what it has " +
        "done so far where the next host can read it, the drain waits for that write, and the " +
        "next host starts from it rather than from nothing. It is finished when a week of host " +
        "replacements costs no build more than the minute its new host takes to start, and the " +
        "fleet's dashboard shows no build lost to a drain.",
      owner: "Release's and Docs' controllers",
      title: "A build survives the replacement of the host it runs on",
    },
    {
      description:
        "One record of verification per change.\n\n" +
        "Verification reads every change the same way, whoever made it and however large it is, " +
        "and says in one place what it found.\n\n" +
        "Today there are four places a change is checked: the unit suites, the browser suites, " +
        "the review of its plan and the reading of its result. Each reports on its own page, in " +
        "its own words, and a reader who wants to know whether a change is ready opens all four " +
        "and puts the answer together themselves. Two of them can disagree, and when they do " +
        "the reader has no way to tell which one read the newer state of the change.\n\n" +
        "The work under this priority gives a change one record of its verification. Each check " +
        "writes its result there, with the commit it read, the command it ran and what it found, " +
        "and the record says which results are current and which were read from an older commit. " +
        "A change is ready when every check it names has a current result and each result is a " +
        "pass, and the record says so in those words.\n\n" +
        "It also covers what happens when a check is wrong. A check that fails on a change that " +
        "is right is a defect of the check, and the record keeps the reason a person gave for " +
        "reading past it, so the next reader sees the same reason rather than the same failure " +
        "with nothing beside it. A check that passes on a change that is wrong is found by the " +
        "change that fixes it, and that change names the check, so the record of the check shows " +
        "it once let a defect through.\n\n" +
        "It is finished when a reader answers whether a change is ready from one page, in under " +
        "a minute, without opening a log, and when the four places a change was checked before " +
        "no longer report anything the record does not already hold. The pages those four places " +
        "drew stay readable for the changes they recorded, and each one says, at its top, where " +
        "the record of a newer change is read instead, so a reader who follows an old link is " +
        "sent to the place that answers.",
      owner: "The build fleet's owner",
      title: "Verification reads every change in the same way",
    },
    {
      description:
        "A search over the docs site finds the page a reader means, by the words they use for " +
        "it rather than the words the page was written in. The work is a list of the hundred " +
        "searches readers made last month that opened no page, each with the page that should " +
        "have answered it, and a change to the search that makes each of them open that page. " +
        "It is finished when that list, read again a month later, holds fewer than ten searches.",
      owner: "The docs controller",
      title: "Docs search finds the page a reader means",
    },
    {
      description:
        `Start with dispatch://${keys.flakyList}.\n\n` +
        "The test suites that fail on a change and then pass on the same change, with nothing " +
        "changed between the two runs, are found and fixed rather than run again until they pass.\n\n" +
        "Each run of the suites records which rows failed and on which commit. A row that fails " +
        "and then passes on one commit is a flaky row, and it is listed with the runs it failed " +
        "in. The work under this priority reads that list every week, fixes the row at the top of " +
        "it, and writes down what made it flaky, so the next row that fails for the same reason " +
        "is fixed the same way.",
      owner: "Verification's controller",
      title: "A failing test row is fixed, never run again",
    },
    {
      description:
        "Every host of the build fleet takes a security patch within a day of its release. " +
        "Today a patch waits for the next image, which is built weekly, so a host can run for " +
        "six days with a patch it does not have. The work is a patch run that builds an image " +
        "the day a patch is released and replaces the hosts with it, one at a time, without " +
        "losing a build; and a page that lists each host with the newest patch it runs.\n\n" +
        "It is finished when that page shows no host more than a day behind, for a month.",
      owner: "The fleet controller",
      title: "Patch within a day",
    },
    {
      description:
        "Nobody asks anybody for anything.\n\n" +
        "A person who opens the product for the first time reaches a working setup in one " +
        "sitting, without asking anybody for anything.\n\n" +
        "The work under it is the first page a new reader sees, the one command that starts " +
        "the stack on their machine, the sample data that command loads, and the short tour " +
        "that walks them from that data to their own. Each step says what it is waiting on " +
        "while it waits, and a step that fails says what to do next in the words of the page " +
        "it failed on. It is finished when five people who have never used the product each " +
        "reach their own first page in under half an hour, reading nothing but what the product " +
        "shows them on the way.",
      owner: "Docs and support",
      title: "A one-sitting setup",
    },
    {
      description:
        "The cost of a merged change is read every day, from what the build fleet and the " +
        "checks spent on it, and the reading falls from one week to the next.\n\n" +
        "The work under it is the reading itself, which today is put together by hand once a " +
        "month; a page that shows it each day with the week before it; and the changes that make " +
        "it fall, chosen from what the reading shows is most of the cost. The first of those is " +
        "the browser suite, which every change runs in full although most changes touch none of " +
        "the pages it reads. A change that touches no page runs the rows that read the pages it " +
        "touches and no other.",
      owner: "The eval controller",
      title: "The cost of a merged change falls each week, as the daily reading measures it",
    },
    {
      description:
        `dispatch://${keys.typedKept} keeps what a person types. A session that stops, because ` +
        "its host was replaced or its connection dropped, resumes where it stopped, with nothing a " +
        "person typed into it lost.\n\n" +
        "Today a stopped session starts again from its last saved turn, and whatever the person " +
        "wrote after that turn is gone. Most of the time that is a sentence or two; once a week " +
        "or so it is a long message written over several minutes, and the person writes it " +
        "again from memory. The work under this priority keeps what a person types where the " +
        "session's next host can read it, as they type it, and the next host offers it back to " +
        "them the moment the session resumes.\n\n" +
        "It is finished when a month of host replacements and dropped connections loses no word " +
        "anybody typed, and when the page that resumes a session says it did so in one line " +
        "rather than leaving the person to notice that nothing changed.",
      owner: "None named",
      title: "Sessions resume where they stopped, with nothing a person typed into them lost",
    },
    {
      description:
        "Every page a reader opens answers in under a second, at the load the product is " +
        "heading to rather than the load it has today.\n\n" +
        "The work under this priority is a load run that opens each page the way a reader does, " +
        "at ten times today's traffic, and records how long each one took to answer; a list of " +
        "the pages that took longer than a second, slowest first; and a change for each page on " +
        "that list that brings it under. The run is part of every release, so a change that " +
        "makes a page slower stops the release that carries it and names the page.\n\n" +
        "It is finished when the run's list is empty for three releases in a row, and when the " +
        "slowest page of each run is shown on the release's own page beside its checks, so a " +
        "reader of the release sees how near the bound the slowest page stood.",
      owner: "The release team",
      title: "Every page answers in under a second at the load we are heading to",
    },
  ] as const;
