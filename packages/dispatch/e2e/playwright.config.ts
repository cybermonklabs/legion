import { fileURLToPath } from "node:url";
import { defineConfig, devices, type Project, type ReporterDescription } from "@playwright/test";
import { baseUrl } from "./api";
import {
  busSpecPattern,
  clockFileOnCommandLine,
  clockProjectNames,
  clockSpecPattern,
  stubProjectNames,
  tagged,
} from "./configurations";
import { expectTimeout } from "./expect-timeout";
import { harnessProcessCount } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import { measuring } from "./measure";
import { plainHttpHost, plainHttpOrigin } from "./plain-http-origin";
import { stubOrigin } from "./stub/origin";
import { stubSelection } from "./stub/selection";

// The plain-HTTP project's origin is a proxy on PLAIN_HTTP_PORT, reached by a host name Chromium
// maps to loopback. The page is a non-loopback plain-HTTP origin, while the proxy forwards to the
// dev sign-in server under its own loopback origin. `plainHttpSpecs` are the files that project
// runs, the origin's own rows and the proxy's; `chromium` and `iphone` ignore them, since they
// open the plain-HTTP name, which only that project maps, and the origin rows' first assertion
// fails on loopback by design.
const plainHttpSpecs = /plain-http-(origin|proxy)\.e2e\.ts/;
// The `iphone`, `webkit` and `firefox` projects run only the rows tagged `@phone` (or the
// `@phone-only` below it), `@webkit` and `@firefox`, written at the end of the test's title.
// Which tests take `@phone` is in `packages/dispatch/README.md`, "Projects"; an engine
// tag names a row for one of two reasons, and a comment above the row says which. Either the
// row exercises one engine behaviour the comment above those projects lists - the usual reason
// - or every measured failure of that row was in that engine, so the row is kept where its
// cause lives: a row green only on an engine its defect was never seen on proves nothing about
// that defect. Two rows carry a tag for the second reason today: `keyed-writes.e2e.ts`'s ask
// answer whose answer is lost (two timeouts in 213 CI runs, both in WebKit) and
// `keyboard-agents-picker.e2e.ts`'s row back after the reader left mid-send (six failures on six
// branches, every one in WebKit). A row that only
// repeats an assertion Chromium already made, and whose failures are not an engine's, carries
// no tag. An untagged test drops out with no failure. The pattern is anchored so a tag matches
// only as a whole whitespace-separated token, never inside a longer one such as `@phones`,
// `x@phone`, `@webkit-iphone` or `@firefox-alone`.
const phoneTagged = tagged("phone");
// A row of the phone projects alone, which `@phone` does not say: `@phone` means "runs on the
// phone AS WELL", and `chromium`, `stub` and `visual` run those rows at their own width. A row
// whose claim exists only below the phone breakpoint carries ` @phone-only` BESIDE its `@phone`,
// and the desktop half of each pair inverts that second tag alone. `@phone` is never inverted:
// a review of the stubbed layer read the three rows that cost when `stub` inverted it, and the
// comment above `stub-phone` at the end of this file holds that reading.
//
// The pair is a selector, not a skip. Each of these rows used to be scheduled in the desktop
// project and call `test.skip` against `testInfo.project.name` in its own body, so the report
// named a row that was never going to run; the tag lets the project that owns the row select it.
// Playwright reads an array of patterns as OR, so a phone project names both tags and takes a row
// carrying either.
const phoneOnlyTagged = tagged("phone-only");
const phoneRowTagged = [phoneTagged, phoneOnlyTagged];
// `delivery-live.e2e.ts`'s one phone row, which `webkit-iphone` owns by itself: it carries no
// `@phone`, since the Chromium phone project never ran it, and no `@phone-only` would say that
// either - that tag would hand it to `iphone`. `chromium` is the only other project the file
// reaches. Both projects name this constant: `webkit-iphone`'s `grep` selects the row by it,
// and `chromium`'s `grepInvert` drops the row by it. The fragment is written here once, so a
// title edit changes both projects together. A second copy of it could miss such an edit and
// leave the row in `chromium`, where its phone assertions fail at the desktop width rather
// than passing unseen.
const webkitPhoneDeliveryRow = /on a phone the delivery page/;
const webkitTagged = tagged("webkit");
const firefoxTagged = tagged("firefox");
// Specs of two Dispatch processes behind the round-robin proxy (e2e/round-robin-proxy.ts), each
// named `*.multiprocess.e2e.ts`. The default run ignores them, since they need both processes and
// the proxy's own routes; two-process mode (DISPATCH_E2E_PROCESSES=2, `bun run e2e:multiprocess`)
// runs them alone, in Chromium, since every other spec runs against one server already.
const multiprocessSpecs = /\.multiprocess\.e2e\.ts$/;
// Specs of the stubbed layer, each named `*.stub.e2e.ts`: a real browser against a recording of
// the API, with no Go server, no Postgres, no fakes, no sign-in and no reset (e2e/stub/). The
// `stub` project at the end of this file runs them and nothing else runs them: this config's own
// `testIgnore` holds the pattern, and so does every project that names a `testIgnore` of its own,
// since a project's overrides this one's. A moved row lives in such a file rather than carrying an
// annotation, because a real-stack spec takes its `test` from e2e/test.ts, which resets the
// database before every row and signs the default context in: a stubbed row left among them would
// pay that fixture for nothing (packages/dispatch/README.md, "The stubbed layer").
const stubSpecs = /\.stub\.e2e\.ts$/;
// The one spec of DISPATCH_E2E_SIGNIN=oidc (e2e/harness-signin.ts), whose servers sign people in
// through the dev OIDC issuer alone: it runs only then, and every other multiprocess spec, which
// signs in through dev sign-in, runs only without it.
const signInSpecs = /\/signin\.multiprocess\.e2e\.ts$/;
if (harnessProcessCount === 2 && process.env.PLAYWRIGHT_BASE_URL) {
  throw new Error(
    "DISPATCH_E2E_PROCESSES=2 runs against two Dispatch servers of this run's own behind the " +
      "round-robin proxy, so it cannot run against PLAYWRIGHT_BASE_URL. Unset one of them."
  );
}

// `DISPATCH_E2E_REUSE_SERVERS=1` says the harness ports name servers that are already running:
// a harness a person started and left listening, or the one `e2e/harness-up.ts` printed for
// another process to read. Any other value is refused rather than quietly read as "no".
//
// The refusal is made here, rather than in the hook, because this evaluates for every run, a
// listing included, where `globalSetup` does not. What the value MEANS - that this run starts
// no stack - is the hook's, and it reads the variable itself, by then knowing that it holds
// "1" or nothing.
function refuseUnknownReuseServers(): void {
  const requested = process.env.DISPATCH_E2E_REUSE_SERVERS;
  if (requested === undefined || requested === "" || requested === "1") return;
  throw new Error(
    `DISPATCH_E2E_REUSE_SERVERS must be "1" or unset, not ${JSON.stringify(requested)}. ` +
      "Leave it unset to have this run start its own stacks (e2e/global-setup.ts), or set it to " +
      "1 to run against a harness you started yourself."
  );
}

refuseUnknownReuseServers();

// THE PORTS ARE UNSET WHEN THIS EVALUATES, AND THAT IS THE DESIGN. Playwright loads this config
// before it runs `globalSetup`, which is what starts the stacks (e2e/global-setup.ts), so in this
// process every harness port is unset and `harnessPorts()` answers 0 for each of them - no
// refusal, no listener addressed, nothing read from them here. Every worker process re-evaluates
// this file AFTER `globalSetup`, with the manifest that hook wrote in its environment, and it is
// that evaluation which decides the worker's `use.baseURL` and every import-time origin beside it
// (e2e/api.ts, e2e/plain-http-origin.ts). The four refusals this file used to make - the unset
// ports, the missing `DISPATCH_E2E_REUSE_SERVERS`, a `--workers` that disagreed with the number
// of harnesses the wrapper had started and a worker count it had started none for - were all
// about a harness that had to be up before Playwright started, which is no longer how a run
// works.
//
// What this run wants of the stubbed layer, read once (e2e/stub/selection.ts): whether it is
// recording, whether it holds a stubbed row at all - which is what decides the static file
// server below - and whether it is the stubbed layer alone, which is what tells `globalSetup` to
// start nothing. That module says why each question is asked and why the third travels to the
// workers in an environment variable.
const stub = stubSelection({
  argv: process.argv,
  env: process.env,
  processes: harnessProcessCount,
  projects: stubProjectNames,
});

// A command that names a wall-clock spec file as a filter while naming no project
// (`clockFileOnCommandLine`, e2e/configurations.ts). The three wall-clock projects
// (`clockProjectNames`, e2e/configurations.ts) are out of the default selection, so no run that
// names no project holds a row of the file such a command named, whatever Playwright then does
// with the rest of the line - for example, answer "No tests found", or run the whole default
// selection, which is what a filter dropped after a `--` leaves (e2e/configurations.ts). No such
// answer names a cure; this says the command that does run the file. Throwing as this module
// evaluates is what puts the message on standard error and the run's status above zero, and
// Playwright prints a config error with a stack after it, so the first line is the command and
// nothing else.
//
// That line names its own worker count. The measurement a wall-clock row makes is a reading
// only in a run one worker wide, and `refuseASharedRun` (e2e/main-thread-hold.ts) fails a
// measuring row in any wider run, so the command printed here says `--workers=1` rather than
// resting on this config's default (`workers: 1` below), which a `--workers` of the reader's
// own would override without changing a word of this line.
//
// It stands under no guard at all, where the reuse-servers refusal above is the only other one
// this file makes: a command line that would list nothing is as wrong in a run of the stubbed
// layer alone as in any other.
const clockFile = clockFileOnCommandLine(process.argv);
if (clockFile !== undefined) {
  throw new Error(
    `bun run e2e -- --project=chromium-alone ${clockFile} --workers=1\n` +
      `\nThat is how ${clockFile} is run, and this command named no project. The wall-clock ` +
      `projects - ${clockProjectNames.join(", ")} - are out of the default selection, because ` +
      "their rows are read from the wall clock and need the machine to themselves, so no run " +
      "that names no project holds a row of that file, whatever Playwright then does with the " +
      'rest of this command line - for example, answer "No tests found", or run the whole ' +
      "default selection, which is what a filter dropped after a `--` leaves. Write the " +
      "project as --project=<name> and never --project <name>: the option is variadic, so the " +
      "file after it would be read as a second project name. To run every wall-clock row in " +
      "all three engines, run `bun run e2e:clock`."
  );
}

// The per-test budget, measured rather than inherited. Playwright's own default is 30 s, chosen
// when this suite ran one row at a time; it now runs four workers on a four-core runner. Read from
// the report.json artifact of 201 ci.yaml runs between 2026-11-05T08:56:19Z and
// 2026-11-05T20:32:13Z (78 merge_group, 119 pull_request, 4 push), at base b7866f96d7fe.
//
// The population is the one this number governs, and the filter is the point of it: the results
// that passed, in that window, on rows of the spec files this tree has that ran under the
// inherited budget rather than one of their own. The filter is per row, not per file, because
// 29 of the tree's 32 `test.setTimeout`/`test.slow()` calls sat inside a single row: a file is
// not out of the population, a row is, and the other rows of `keyed-writes`, `live-socket`,
// `phone`, `refetch-budget`, `claim-refilling`, `composer-body-cap`, `machine-login` and
// `threads-order` were governed by this budget whatever their one slow neighbour asked for. Only
// `prefix-links`, `reference-cards` and `reference-titles` set a timeout for every row they held.
//
// Derive it from the measurement rather than from the sources: a report carries, per row, the
// timeout that row ran under, so a result taken at its project's own timeout is one this budget
// governed, and the filter cannot age. A source-level filter cannot be written as one line - a
// call inside a row's body is the row's and a call at module scope is the file's, which is an AST
// question, and `--list` reads module scope only, so it misses all 29.
//
//   jq -r '(.config.projects|map({key:.name,value:.timeout})|from_entries) as $c
//     | [..|objects|select(has("specs"))|.specs[]][] | . as $s | $s.tests[]
//     | select(.timeout == $c[.projectName]) | .results[] | select(.status=="passed")
//     | [($s.file|sub(".*/";"")), .projectName, .duration] | @tsv' <report.json…>
//
// then keep the rows of files `ls e2e/*.e2e.ts` lists, which drops the window's results of files
// this tree does not have - 1,560 of them in 12 files, other branches' rows. Compare `passed`
// results alone: a skipped row reports the static timeout, never the one its body would have set.
//
// Over that population: 320,101 results, median 2,543 ms, 95th percentile 6,773 ms, 99th
// 9,886 ms, 99.9th about 15,097 ms (15,056 by floor, 15,101 by nearest rank), maximum 29,856 ms,
// in deep-links.e2e.ts's "emitted document item hrefs select and scroll their anchored thread" on
// WebKit. Over the whole of what this tree has, rows with their own timeout included, the
// maximum is 126,560 ms, and the 21 results above this budget are all in three rows of
// agent-list-refilling.e2e.ts, whose rows asked for 150 s to 300 s themselves that day.
//
// What the window bounds, and what it does not. The population is passing results, and every
// governed row of the window ran under Playwright's 30 s default, so a row that wanted longer was
// killed rather than measured: 27 governed results timed out at that cap and are not in the
// population at all - 19 in pictures.e2e.ts on chromium, 5 in deep-links.e2e.ts on firefox and
// one on WebKit, which is the very row that set the figure below, and 2 in keyed-writes.e2e.ts on
// WebKit, each ending between 30,000 and 30,006 ms. So 29,856 ms is the slowest result that
// survived the cap, not the distribution's maximum, and the tail above 30 s is unknown.
//
// The budget does not rest on that figure being a maximum. It is sized to let a healthy row
// finish, and the distribution of rows that did finish says what healthy costs: 60 s is 2.01
// times the slowest survivor, 4.0 times the 99.9th percentile and 24 times the median, no
// governed result of the window reaches it, and nothing in the window shows a row finishing its
// work and needing more. A censored tail changes what the maximum means, not what the budget has
// to cover; a row that hangs still fails inside a minute.
// It lengthens no row's work; a row that needs it has already lost whatever it was waiting for.
// Raise it only from a measurement of the same shape, over the same population.
const testTimeout = 60_000;

// The per-action deadline, and the one timeout Playwright leaves at 0 by default - no deadline at
// all, so an action whose target has gone runs until the row's budget ends and is reported at
// whatever line the row's `finally` holds rather than at the call that hung. A 60 ms product race
// cost 120 s twice that way, at `await context.close()`. It bounds one
// action - a click, a fill, a press - and not a row: an `expect` carries `expectTimeout`, a whole
// row `testTimeout` above, and a navigation its own `navigationTimeout`, which is set apart from
// this one and stays 0 (node_modules/.bun/playwright@1.64.1/node_modules/playwright-core/lib/
// coreBundle.js:64256-64257). It is the context's default timeout as well (`actionTimeout || 0`,
// node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/index.js:360), so a
// `waitForResponse` or `waitForFunction` that names no timeout of its own takes it too. The
// longest such wait this bound was read against is `replayed()` (e2e/keyed-writes.ts), which
// answers the 5 s server hold of keyed-send.e2e.ts's comment row, well inside this.
//
// Derived from the population `testTimeout` above measures, not asserted: over those 320,101
// passing results of 201 ci.yaml runs the slowest WHOLE row is 29,856 ms, so no single action in
// any of them reached 30 s. An action a governed row can afford at all is under that row's 60 s,
// since the row pays for everything else it does out of the same budget. That leaves the band
// between, and 45 s sits in it: above every passing result the window measured, and below the
// budget that would otherwise swallow the failure.
//
// The same limit applies as to the budget above, rather than being papered over: the population
// is censored at Playwright's old 30 s default, where 27 governed results were killed (19 in
// pictures.e2e.ts, 6 in deep-links.e2e.ts, 2 in keyed-writes.e2e.ts), so the tail above 30 s is
// unknown and a governed row's single action between 30 s and 45 s has been measured by nobody.
// Move it only on a measurement of the same shape.
const actionTimeout = 45_000;

// Two-process mode's one project: the multiprocess specs, in Chromium, the sign-in spec alone under
// DISPATCH_E2E_SIGNIN=oidc and every other one without it.
//
// `retries: 0`, against the one retry the run takes on CI, and for a reason of its own: the
// `-alone` projects below also set it, but their argument is about the wall clock and does not
// reach here. This project's argument is that nothing publishes its flaky rows. The job that
// runs it (.github/workflows/dispatch-browser.yaml's multiprocess job) writes no blob report,
// and the merge job that reports the run's flake rate reads the shard and alone legs' blobs
// alone, so a row that failed and passed on a retry here would appear in no rate and no list.
// Its test-results upload is `if: failure()`, so a retried row would leave no trace either. With
// no retry the job stays what it has always been: a failed row fails it, the upload runs, and
// the trace of that one attempt is kept (`trace: 'retain-on-first-failure'` below). A blob leg
// for this job would end the argument, and there is none.
const multiprocessProjects = [
  {
    name: "chromium",
    testMatch: harnessSignIn === "oidc" ? signInSpecs : multiprocessSpecs,
    testIgnore: harnessSignIn === "oidc" ? undefined : signInSpecs,
    use: { ...devices["Desktop Chrome"] },
    retries: 0,
  },
];

// The three rows of `heavy-bodies.e2e.ts` that read where a reader's place ends up once a long
// body fills under them. The compensation they measure is layout Chromium and WebKit anchor
// differently, and those are the two engines it was ever measured on, so `firefox-alone` below
// inverts them. Each fragment names one row of that file and no other.
const readersPlaceRows =
  /a long message arriving above the reader|a reader who scrolls while a long body|Jump to latest keeps a newest long turn/;

// The one spec of the containerised visual review (`visual.e2e.ts`), which runs in the `visual`
// and `visual-phone` projects at the end of this list and in no project above them: a project
// whose configuration key equals one of theirs - the same engine, viewport, origin and
// server-process count - would run the same row twice, which
// e2e/__tests__/row-configurations.test.ts refuses. `iphone` is that project for `visual-phone`,
// which spreads the same device, and the three other projects that name a `testIgnore` name
// this one too for the reason given above `webkit`: without a `testMatch` a project sees every
// spec in this directory, so the ignore is what keeps this file to its own two projects.
const visualSpecs = /visual\.e2e\.ts$/;

// Every project that runs as wide as the run's own workers.
const parallelProjects = [
  // The desktop half of the pair: every row of the suite except the three kinds this project is
  // not the one for. A `@phone-only` row has no desktop case to make, the one row of
  // `delivery-live.e2e.ts` that `webkit-iphone` owns has none either, and a row whose claim is a
  // delivery the outbox makes over a bus is in a file of its own that this project's
  // `testIgnore` holds (`busSpecPattern`, e2e/configurations.ts), which `chromium-bus` runs.
  {
    name: "chromium",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
    ],
    grepInvert: [phoneOnlyTagged, webkitPhoneDeliveryRow],
    use: { ...devices["Desktop Chrome"] },
  },
  {
    name: "iphone",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
    ],
    grep: phoneRowTagged,
    use: { ...devices["iPhone 13"], browserName: "chromium" as const },
  },
  // WebKit runs the rows a WebKit decision can change, and nothing else: it selects by the
  // `@webkit` tag, so each row it runs carries that tag and a comment naming the clause below it
  // exercises. Every clause here names one engine behaviour and the rows that exercise it.
  // Intrinsic widths of capped paragraphs in auto table layout: `markdown-table-width`'s wide row.
  // Collapsed borders and cell alignment: `markdown-table-width`'s looks row.
  // Scroll containment in each host: `markdown-table-width`'s each-place rows.
  // Caret placement after a click in a cell: `markdown-table-width`'s edits row.
  // Where a caret lands beside a collaborator's own caret: `collab-cursor`'s three rows.
  // A closed select's `change` dispatched inside the key's own task, which the live header
  // pickers' keyboard-step rule rests on: all five rows of `keyboard-session-pickers`.
  // The keys a text box takes, and how the engine takes the focus out of one on Tab, which the
  // Agents composer's Issue list is driven by: the five rows of `keyboard-agents-picker` that
  // drive that list from the keyboard, and the row of `table-controls-interactions` that Tab
  // and Escape never leave a panel for the page behind it. It leaves a list's text box by Tab
  // on a page and by Shift+Tab in a dialog, and reads the focus on the list's trigger.
  // A press opens Hand on's shared listbox and a person can be picked: the Inbox move rows in
  // `asked-of` and `issue-page-m`. Where the shared list focuses its text box, which options
  // typing leaves, and which keys close the list or pick a person: the list sweep in
  // `table-controls-interactions`.
  // Focus at the phone Inbox options panel and the chips beside it: four
  // `table-controls-interactions` rows walk the chips by Tab, open the overflow panel and pick
  // a chip by pointer, press Escape on the closed Inbox options trigger with selection active,
  // and recover focus inside Inbox options when Mark all read goes.
  // A send held open across two in-app navigations, with the row's draft, its picker and its
  // Reply held until the server answers: `keyboard-agents-picker`'s row back after the reader
  // left mid-send, which carries `@webkit` alone because each of its six measured failures was
  // in WebKit.
  // The engine's cancellation of a chunk the navigation away from it left downloading, and the
  // margin hold's frame and scroll order: seven `deep-links` rows - the held chunk's, the press
  // raced against the landing's own frames, the two hidden-editor rows that run with the page's
  // animation frames held, the per-frame scroll of a past version's landing, the placement the
  // margin's own scroll must not move, and the composer opened from the document after a comment
  // link, whose selection bar the landing's frames can carry off screen.
  // IndexedDB-backed recovery of an edit the server has not taken: three `offline-edits` rows -
  // the edit restored across a reload, the acknowledged one cleared, and two tabs holding two
  // connections to one store.
  // The SVG parser, the shadow DOM and the ELK layout a diagram draws through: `mermaid`'s one
  // row.
  // A Web Worker's chunk, its deadline and a paint that arrives after it: `heavy-streamed-turn`'s
  // row, where the body grows under its own paint as a turn streams. The body a reader opens is
  // `heavy-bodies`, which runs in `webkit-alone` below, since its rows are read from the clock.
  // The one-socket invariant: `live-socket`'s row that a tab holds one live socket for every live
  // view, since WebKit is the engine iOS Safari opens every subscription in.
  // The keyed write path's request failure, its abort, a tab's storage across a reload and the
  // ask before a tab unloads: nine `keyed-writes` rows and two `keyed-send` rows, one of which
  // asks whether the engine's IndexedDB gives a kept upload its `File` back, which WebKit's does
  // not. One of those nine, the ask answer whose answer is lost, carries `@webkit` alone: both of
  // its measured failures were in WebKit.
  // The reload line a read-only admission names: `doc-reload-line`'s one row, which reads the
  // socket the engine reconnects and the paint after it.
  // A focused control taken away, itself or with a parent, which the HTML spec's focus fixup
  // does with no `focusout`, is read by rows of `table-controls` and
  // `table-controls-interactions`: the page-own focus row, the row whose focused row a
  // live update takes away, the row that Edit priorities opens its list in view with the focus in
  // its text box and Escape gives the focus back, whose Escape takes the focused text box away,
  // its row that Change answer opens the answer form with its first choice whole in the window,
  // whose button takes itself away, its row that an ask withdrawn
  // while the reader types its answer in the Inbox's list takes none of their next keys as text,
  // whose answer box the record takes away, its row that a Conversation turn resolved
  // elsewhere while its Reply holds the focus hands the focus into no other turn, whose turn the
  // Open filter takes away, its row that a pinned card unpinned on another device while its
  // Unpin holds the focus hands the focus into no other card, whose card the Pinned tab takes
  // away, its row that a date the reader gives the search bar's Updated since is their press,
  // whose box the date takes away, its row that a Snooze pick in the reading column's head
  // takes none of the reader's next keys as text, whose Snooze the snoozed row takes away, its
  // row that clear brush window pressed with the Window control scrolled out of sight scrolls
  // the Delivery page nothing, whose button the cleared brush takes away and whose landing each
  // engine scrolls into view its own way, its row that a bulk Dismiss deep in the Inbox's list
  // hands the focus to the row now at the marked row's place in sight, whose bar and rows the
  // Dismiss takes away, its row that a bulk action that takes the marked rows out of the project
  // List's view hands the focus to the row now at their place, whose bar and rows the action
  // takes away, its row that Unpin on a pinned agent keeps the keyboard focus on a control in
  // sight, whose row the unpin moves to its new place, its row that a thread's Dismiss in the
  // Inbox's list scrolls nothing, and its row that the same Dismiss at 1440 leaves a reading
  // column that can scroll where it stood, whose row the Dismiss takes away, its five rows that a control
  // held under the reader's press keeps the keyboard focus - the Inbox's Decline dialog, a
  // references Retry on the Artifacts tab, the Inbox card's Referenced by Retry, Unfollow and
  // Unsubscribe on an Inbox card's recipients, and a group card's Rename in the Session groups
  // dialog - which a native `disabled` takes the focus from, its row that offline, Take out
  // of epic hands the focus to the marked row's checkbox in the render the bar goes, whose bar
  // and rows the action takes away and whose frames each engine paces its own way, and its row
  // that an epic group's Merge hands the focus to the Epic actions of the heading line now at
  // their place, whose heading line the merge takes away with the focused Epic actions.
  // Measured in WebKit as well as Firefox:
  // neither fires a `focusout` for it. And a table scrolled while one of its rows holds the
  // focus, whose row the virtual list takes away out of sight: `table-controls`'s
  // scrolling-table row.
  // The order in which the engine fires a text box's blur and lets React commit the save the
  // blur made, which takes the box away: `issue`'s row that Enter in the title's editor, and a
  // click outside it, close it and leave the next key to the page: Enter blurs the box
  // (`saveTitleOnEnter` in `IssueHeader.tsx`) and a click on the page's text blurs it too, so the
  // box no longer holds the focus when the save takes it away.
  // The engine's own Tab order - a stop for each field of a date box, one for a radio group -
  // which decides when a Tab leaves a panel's last control, where the panel puts the focus on its
  // trigger: the row of `table-controls-interactions` that Tab and Escape never leave a panel
  // for the page behind it.
  // How the engine lays out a scroll box, lands a wheel step's scroll and clamps a scroll, which
  // a panel cut to a short window is scrolled by: the row of `table-controls-interactions` that
  // such a panel scrolls to its last control, by the wheel and by Tab.
  // How the engine names a download from the `filename*` and `filename` of its
  // `Content-Disposition`, and whether it asks the server again for a download address it holds,
  // where an older version's name changes once a newer one exists: `download-names`'s six rows.
  // WebKit writes each space of the name it read from `filename*` as `_`, which the row of a name
  // with spaces reads.
  // The following tester rows are in `table-controls` and `table-controls-interactions`.
  // The rows the round-25 tester pinned, each measured in this engine: the
  // rows that the issue header's Status list keeps the option its arrows mark active inside its
  // box, that a second Enter on the held Snooze selected asks leaves the focus where the pick
  // alone puts it, that the Delivery page's Filter panel and the Inbox's Type list draw no count
  // before the read they count answers, that a Move with only closed issues marked keeps no
  // press live, that each chip Tab reaches in the Inbox's Filter panel stands wholly inside it,
  // and that taking off the Inbox's only narrowing at 390 leaves the focus on a control in sight.
  // The rows the round-26 tester pinned, each measured in this engine: the
  // rows that the shared list keeps the option it marks active inside its box when a typed word
  // narrows it and when Enter ticks a value, that the Delivery page's session-groups editor, the
  // project List's Claimed by and header filters and an Inbox card's Reaches draw no count before
  // the read they count answers, that a double click on a marked row's held control and the List
  // bar's partly cut landing leave the focus where it belongs, and that a Board move whose dry run
  // is out leaves the focus where the reader's click put it.
  // The rows the round-27 tester pinned, each measured in this engine: the
  // rows that with the agent list refused the project List's header filters draw each count the
  // list does not decide, that a Tab onto the moving card's link while a Board move's dry run is
  // out leaves the focus on the moved card, and that the selection bar's return shows its landing
  // whole by the least scroll: to a row the table has not drawn, to a row at the place cut by 70%,
  // and at 390 to a checkbox cut by the window's bottom edge.
  // The rows the round-28 tester pinned, each measured in this engine: the
  // rows that with the agent list refused the project List's header filters keep each count the
  // list does not decide while a later poll of the list is out, and that the selection bar's
  // return shows its landing whole by the least scroll: on the Inbox after Dismiss with the row
  // marked last cut by 30%, after Dismiss with it cut by 70% and after Snooze with it cut by 70%,
  // and at 390 on the List after Take out of epic with the rows marked last far below the view.
  // The rows the round-29 tester pinned, each measured in this engine: the
  // rows that with the agent list refilling from the start the project List still says the list is
  // refilling while a poll is out five minutes on; that a `j` while the selection bar's landing is
  // owed leaves the focus on a control of the Inbox list once the rows the bar took have gone; that
  // after the Inbox bar's Snooze lands with the pointer travelling the list's box scrolls by
  // nothing; that the project List's box keeps its frame after Take out of epic lands; and that with
  // Take out of epic's writes held and both marks unticked the List keeps the focus on the list.
  // The Inbox's reading view (INFRA-5200): `table-controls-interactions` covers Clear selection at
  // 390 with one row marked and another row's reading view open. Focus lands on the view's scroller.
  // HTML drag and drop, which the engine dispatches to the element under the pointer by its own
  // rule and which the target must take with `preventDefault` for a drop to land: `priorities`'
  // one drag row, which drags a row of the priorities table by its grip and reads the order back.
  // The events the engine fires for a socket the server closes right after the handshake, where
  // an `error` before the `close` would hide the close code the page stops on: `live-socket`'s
  // retired-build row, whose socket Dispatch closes with 4002 as it opens.
  // The view chooser's rows in `issue-page-d`, each closing its menu with the focus on the control
  // it belongs to: Space on its checked choice, for which this engine sends no click; a second
  // press on its control, whose press and click this engine orders by its own focus rule for a
  // pressed button; and Outline pressed while its menu is open, the press taking no focus as
  // Safari's takes none, so the sheet's Escape reads where this engine leaves the focus.
  // Without a `testMatch` the project would see every spec in this directory, so it names the
  // same `testIgnore` as `chromium`: no tagged row may sit in a plain-HTTP, multiprocess,
  // clock-read or bus spec, and `heavy-bodies.e2e.ts` belongs to `webkit-alone` alone. That ignore
  // keeps the clock-read files in the `-alone` projects at the end of this list. The other
  // parallel projects that name the ignore also leave these files out.
  {
    name: "webkit",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
    ],
    grep: webkitTagged,
    use: { ...devices["Desktop Safari"] },
  },
  // The live view's phone layout (its keyboard cap, gutter and scroll locks), its model
  // pill's ellipsis (the two engines lay out a flex child's min-width differently), the
  // header's model and thinking pickers on a phone, what the Conversation's floating pills
  // cover on a phone, the decision card's phone layout on Dashboard
  // (`decision-card-first-line.e2e.ts`'s phone row), which WebKit lays out from its own flex and
  // container-query engine, and the one-socket invariant also run in WebKit, the engine iOS
  // Safari uses. So does an empty box that grows with its text, which WebKit sizes without its
  // placeholder and the touch floor holds to one line: `ask-header-at-width`'s row on the empty
  // reason box and answer box.
  // So do the nine phone Inbox rows (bar and chips, reading strip, keyboard and navigation),
  // the two Snooze refusals that must wrap without widening the page, the phone reading view
  // row that answers, reviews and hands on a question, and the three rows in which a dialog meets
  // More (the search bar opened over it, Request changes and Reviews opened in it), as on an
  // iPhone.
  // This project keeps its file `testMatch` and its title `grep` rather than an engine tag. The
  // titles select only those rows. Playwright reads an array of regexes as OR
  // (`createTitleMatcher` answers on the first that matches), so adding a tag beside the titles
  // below would widen the project rather than narrow it.
  // One of those rows, `delivery-live.e2e.ts`'s phone row, is this project's alone, and
  // `chromium` inverts it. Both name `webkitPhoneDeliveryRow`, the one place that title
  // fragment is written, and the comment above it says why the row is this project's.
  {
    name: "webkit-iphone",
    testMatch:
      /\/(?:agent-view|agent-view-settings|phone-conversation|delivery-live|live-socket|decision-card-first-line|ask-header-at-width|inbox-phone|inbox|inbox-reading-pane)\.e2e\.ts$/,
    grep: [
      /on a phone the live view|a document-scrolling route|covers none of|a capped model name|the header shows the session's reported model|a tab holds one live socket for every live view|on a phone the decision card|the empty Request changes reason box/,
      webkitPhoneDeliveryRow,
      /on a phone the Inbox lists its first row/,
      /on a phone an opened item's card body starts/,
      /on a phone with the keyboard up an opened item/,
      /on a phone the navigation is one tap away while the Inbox loads/,
      /on a phone a narrowed Inbox shows its filter chips/,
      /on a phone emptying a search the address brought/,
      /on a phone an opened item's strip comes first in the focus order/,
      /on a phone f opens the search and h opens More/,
      /on a phone a question withdrawn while the reader answers it/,
      /on a phone the search bar's key over an open More/,
      /on a phone Escape in Request changes opened from More/,
      /on a phone the approval chip and Request changes, pressed in More/,
      /a refused snooze wraps beside its own control and never widens the page:/,
      /on a phone the reading view answers a decision block/,
    ],
    use: { ...devices["iPhone 13"] },
  },
  // Firefox runs the rows a Firefox decision can change, and nothing else: it selects by the
  // `@firefox` tag, so each row it runs carries that tag and a comment naming the clause below it
  // exercises. Every clause here names one engine behaviour and the rows that exercise it.
  // Intrinsic widths of capped paragraphs in auto table layout: `markdown-table-width`'s wide row.
  // Collapsed borders and cell alignment: `markdown-table-width`'s looks row.
  // Scroll containment in each host: `markdown-table-width`'s each-place rows.
  // Caret placement after a click in a cell: `markdown-table-width`'s edits row.
  // Native editing over what follows a block's last line break, which this engine mishandles:
  // `code-line-replace`'s two rows.
  // The engine's focus rule for a click on a link inside the editor, where Firefox focuses the
  // editing host rather than the link: `picture-link-click`'s one row.
  // A closed select's `change` dispatched inside the key's own task, which the live header
  // pickers' keyboard-step rule rests on: all five rows of `keyboard-session-pickers`.
  // The keys a text box takes, and how the engine takes the focus out of one on Tab, which the
  // Agents composer's Issue list is driven by: the five rows of `keyboard-agents-picker` that
  // drive that list from the keyboard, and the row of `table-controls-interactions` that Tab
  // and Escape never leave a panel for the page behind it. It leaves a list's text box by Tab
  // on a page and by Shift+Tab in a dialog, and reads the focus on the list's trigger.
  // The engine's cancellation of a chunk the navigation away from it left downloading, and the
  // margin hold's frame and scroll order: seven `deep-links` rows - the held chunk's, the press
  // raced against the landing's own frames, the two hidden-editor rows that run with the page's
  // animation frames held, the per-frame scroll of a past version's landing, the placement the
  // margin's own scroll must not move, and the composer opened from the document after a comment
  // link, whose selection bar the landing's frames can carry off screen.
  // IndexedDB-backed recovery of an edit the server has not taken: three `offline-edits` rows -
  // the edit restored across a reload, the acknowledged one cleared, and two tabs holding two
  // connections to one store.
  // The SVG parser, the shadow DOM and the ELK layout a diagram draws through: `mermaid`'s one
  // row.
  // A Web Worker's chunk, its deadline and a paint that arrives after it: `heavy-streamed-turn`'s
  // row, where the body grows under its own paint as a turn streams. The body a reader opens is
  // `heavy-bodies`, which runs in `firefox-alone` below, since its rows are read from the clock.
  // The one-socket invariant: `live-socket`'s row that a tab holds one live socket for every live
  // view, which must hold in every engine people read in.
  // The socket rotation the engine makes a page spend, and the reads the page makes around it:
  // `live-socket`'s rotation row, which this engine failed with an extra read of the issue, and
  // a row is kept in the project that failed it so that failure cannot come back unseen.
  // The keyed write path's request failure, its abort, a tab's storage across a reload and the
  // ask before a tab unloads: eight `keyed-writes` rows and two `keyed-send` rows, whose upload
  // row carries the kept-file question with it.
  // The reload line a read-only admission names: `doc-reload-line`'s one row.
  // A focused control taken away, itself or with a parent, for which this engine fires no
  // `focusout`, as measured above `webkit`: the rows of `table-controls` and
  // `table-controls-interactions` that the `webkit` clause names
  // for it, from its page-own focus row to its row that offline, Take out of epic hands the focus
  // to the marked row's checkbox, and its scrolling-table row, whose focused row a scroll takes
  // away. Each of those rows carries `@firefox` as well as `@webkit`, and its own comment names
  // this clause.
  // The order in which the engine fires a text box's blur and lets React commit the save the blur
  // made, which takes the box away: `issue`'s row that Enter in the title's editor, and a click
  // outside it, close it and leave the next key to the page, as above `webkit`.
  // The engine's own Tab order - a stop for each field of a date box, one for a radio group -
  // which decides when a Tab leaves a panel's last control, where the panel puts the focus on its
  // trigger: the row of `table-controls-interactions` that Tab and Escape never leave a panel
  // for the page behind it.
  // How the engine lays out a scroll box, lands a wheel step's scroll and clamps a scroll, which
  // a panel cut to a short window is scrolled by: the row of `table-controls-interactions` that
  // such a panel scrolls to its last control, by the wheel and by Tab.
  // How the engine names a download from the `filename*` and `filename` of its
  // `Content-Disposition`, and whether it asks the server again for a download address it holds,
  // where an older version's name changes once a newer one exists: `download-names`'s six rows.
  // The following tester rows are in `table-controls` and `table-controls-interactions`.
  // The rows the round-25 tester pinned, each measured in this engine: the
  // rows that the issue header's Status list keeps the option its arrows mark active inside its
  // box, that a second Enter on the held Snooze selected asks leaves the focus where the pick
  // alone puts it, that the Delivery page's Filter panel and the Inbox's Type list draw no count
  // before the read they count answers, that a Move with only closed issues marked keeps no
  // press live, that each chip Tab reaches in the Inbox's Filter panel stands wholly inside it,
  // and that taking off the Inbox's only narrowing at 390 leaves the focus on a control in sight.
  // The rows the round-26 tester pinned, each measured in this engine: the
  // rows that the shared list keeps the option it marks active inside its box when a typed word
  // narrows it and when Enter ticks a value, that the Delivery page's session-groups editor, the
  // project List's Claimed by and header filters and an Inbox card's Reaches draw no count before
  // the read they count answers, and that a double click on a marked row's held control and the
  // List bar's partly cut landing leave the focus where it belongs.
  // The rows the round-27 tester pinned, each measured in this engine: the
  // rows that with the agent list refused the project List's header filters draw each count the
  // list does not decide, that a Tab onto the moving card's link while a Board move's dry run is
  // out leaves the focus on the moved card, and that the selection bar's return shows its landing
  // whole by the least scroll: to a row the table has not drawn, to a row at the place cut by 70%,
  // and at 390 to a checkbox cut by the window's bottom edge.
  // The rows the round-28 tester pinned, each measured in this engine: the
  // rows that with the agent list refused the project List's header filters keep each count the
  // list does not decide while a later poll of the list is out, and that the selection bar's
  // return shows its landing whole by the least scroll: on the Inbox after Dismiss with the row
  // marked last cut by 30%, after Dismiss with it cut by 70% and after Snooze with it cut by 70%,
  // and at 390 on the List after Take out of epic with the rows marked last far below the view.
  // The rows the round-29 tester pinned, each measured in this engine: the
  // rows that with the agent list refilling from the start the project List still says the list is
  // refilling while a poll is out five minutes on; that a `j` while the selection bar's landing is
  // owed leaves the focus on a control of the Inbox list once the rows the bar took have gone; that
  // after the Inbox bar's Snooze lands with the pointer travelling the list's box scrolls by
  // nothing; that the project List's box keeps its frame after Take out of epic lands; and that with
  // Take out of epic's writes held and both marks unticked the List keeps the focus on the list.
  // The Inbox's reading view (INFRA-5200): `table-controls-interactions` covers Clear selection at
  // 390 with one row marked and another row's reading view open. Focus lands on the view's scroller.
  // HTML drag and drop, where Firefox starts no drag whose `dragstart` carries no data, so the
  // grip writes the id it moves into the drag: `priorities`' one drag row, which drags a row of the
  // priorities table by its grip and reads the order back.
  // The view chooser's rows in `issue-page-d`, each closing its menu with the focus on its control:
  // Space on its checked choice, for which this engine sends the press's click where Chromium and
  // WebKit send none, and a second press on its control, whose press and click this engine orders
  // by its own focus rule for a pressed button.
  // The `testIgnore` is `chromium`'s, for the reason given above `webkit`.
  {
    name: "firefox",
    testIgnore: [
      plainHttpSpecs,
      multiprocessSpecs,
      clockSpecPattern,
      busSpecPattern,
      visualSpecs,
      stubSpecs,
    ],
    grep: firefoxTagged,
    use: { ...devices["Desktop Firefox"] },
  },
  // The one row of `shell.e2e.ts` that follows a Download link before a chunk fails. It keeps its
  // file `testMatch` and its title `grep` rather than an engine tag, for the reason given above
  // `webkit-iphone`: one row is as narrow as a tag would make it, and a tag added beside the
  // title below would be read as OR and widen the project.
  {
    name: "firefox-download-navigation",
    testMatch: /shell\.e2e\.ts/,
    grep: /a chunk that fails after a Download link was followed reloads the page/,
    use: { ...devices["Desktop Firefox"] },
  },
  {
    name: "chromium-plain-http",
    testMatch: plainHttpSpecs,
    use: {
      ...devices["Desktop Chrome"],
      baseURL: plainHttpOrigin,
      launchOptions: { args: [`--host-resolver-rules=MAP ${plainHttpHost} 127.0.0.1`] },
    },
  },
  // The keyed write path's sign-out rows on that same plain-HTTP origin, which is no secure
  // context, so the browser has no `navigator.locks`: there a tab holds the person's writes for
  // another tab's sign-out on the lease that tab renews (`SIGN_OUT_RENEW_MS`,
  // `SIGN_OUT_LEASE_MS`), which a secure context never reaches.
  {
    name: "chromium-plain-http-sign-out",
    testMatch: /keyed-writes\.e2e\.ts/,
    grep: /a sign-out/,
    use: {
      ...devices["Desktop Chrome"],
      baseURL: plainHttpOrigin,
      launchOptions: { args: [`--host-resolver-rules=MAP ${plainHttpHost} 127.0.0.1`] },
    },
  },
] satisfies Project[];

/**
 * The projects a command names: the rows whose claim is a wall-clock time, with the machine to
 * themselves.
 *
 * Each sets `default: false`, which leaves all three out of a run that names no project and
 * takes nothing from a run that names one. `filterProjects` answers
 * `projects.filter(p => includeNonDefault || p.default)` where the command line named no
 * project, and ignores `default` altogether where it named any (`function filterProjects` at
 * node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/runner/index.js:2134);
 * `default?: boolean` is a field of `TestProject` and is `true` where it is unset
 * (playwright/types/test.d.ts:170). So `--project=chromium-alone` selects this project as it
 * always did, `bun run e2e:clock` selects all three, and a run that names none holds no row of
 * theirs.
 *
 * That field is also what keeps a file filter cheap, and it replaced something that did not.
 * Each of these projects named every project before it in `dependencies`: that ordered the run,
 * and it also pulled the whole suite in behind any
 * command naming one of their files, because a filter narrows a project it selects and
 * never a project selected to run before it. With no dependency and no place in the default
 * selection, such a command now selects nothing at all, so the configuration refuses it at the
 * top of this file and prints the command that runs the file.
 *
 * What gives these rows the quiet machine is no longer the order they run in: it is a run one
 * worker wide. For the rows that measure through `e2e/main-thread-hold.ts` the row itself holds
 * the run to that: its guard fails a measuring row in a run of more than one worker rather than
 * letting it report a reading of what the other workers were running, so such a reading survives
 * only where it was taken alone, whatever project it was taken in. `agent-workspace-timing.e2e.ts`
 * and `agent-workspace-budget.e2e.ts` read their own clocks rather than using that guard.
 * For those files, the refusal at the top of this file prints `--workers=1`, and
 * `bun run e2e:clock` names it too.
 *
 * Each still caps its own workers at one, which holds a project's own rows to one at a time
 * however wide the run is: the `workers: 1` below is this config's default, which a command
 * line replaces, and CI names its own (.github/scripts/dispatch-browser-shard-suite.sh and
 * dispatch-browser-alone-suite.sh). Playwright 1.64.1 takes that cap per project -
 * `testProject.workers`, "The maximum number of concurrent worker processes to use for
 * parallelizing tests from this project"
 * (node_modules/.bun/playwright@1.64.1/node_modules/playwright/types/test.d.ts:761), which its
 * dispatcher holds a project's running jobs to (`_workerLimitPerProjectId`,
 * `playwright/lib/runner/index.js`) - and the run's own `workers` stays what it was given, so
 * the rest of the suite runs as wide as ever. A worker here resolves a stack as any other
 * worker does (`TEST_PARALLEL_INDEX`, e2e/harness-ports.ts), so these rows run against one
 * stack's harness while the other stacks stand idle.
 *
 * Each engine keeps the rows it ran. `heavy-bodies.e2e.ts` ran in `chromium`, `firefox` and
 * `webkit`, for the reasons written above those projects, and runs here in all three;
 * `nested-directive.e2e.ts` ran in `chromium` alone and runs in `chromium-alone` alone, as does
 * `agent-workspace-timing.e2e.ts`, whose rows time the live view and the Agents page in the one
 * engine the timed halves are claimed for (the untimed halves of those checks stay in `chromium`
 * and `iphone`, in `agent-view-cost.e2e.ts` and `agents-window.e2e.ts`).
 * `agent-workspace-budget.e2e.ts` also runs only in `chromium-alone`. It times a sleeping
 * conversation's wake after exercising the pane and subscription budget.
 *
 * These three select by `testMatch` alone, where `webkit` and `firefox` select by an engine tag:
 * their axis is the file, not a behaviour. Every row of a clock-read file runs here whatever it
 * asserts, because what puts it here is that its claim is a wall-clock time, and
 * `heavy-bodies.e2e.ts` carries no engine tag at all - the two tagged projects ignore it.
 *
 * Each also sets `retries: 0`, which Playwright takes per project as it takes `workers`,
 * against the one retry the run takes on CI. The reason is these rows' own, and holds whatever
 * the reporting around them does: a row whose claim is a wall-clock time has nothing to gain
 * from a second attempt, because a threshold that a regression misses half the time would fail
 * the first attempt, pass the retry, be reported `flaky`, and leave the run green where it
 * should be red. The multiprocess project above sets the same value on a different argument.
 */
const aloneProjects = [
  {
    name: "chromium-alone",
    default: false,
    testMatch: clockSpecPattern,
    use: { ...devices["Desktop Chrome"] },
    workers: 1,
    retries: 0,
  },
  {
    name: "firefox-alone",
    default: false,
    testMatch: /heavy-bodies\.e2e\.ts/,
    grepInvert: readersPlaceRows,
    use: { ...devices["Desktop Firefox"] },
    workers: 1,
    retries: 0,
  },
  {
    name: "webkit-alone",
    default: false,
    testMatch: /heavy-bodies\.e2e\.ts/,
    use: { ...devices["Desktop Safari"] },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/**
 * The project whose stack runs a bus (`busProjectNames`, e2e/configurations.ts): the rows whose
 * claim is a delivery Dispatch's outbox makes, which runs only where the server has NATS.
 * `e2e/global-setup.ts` sees it among the run's projects and has the pool start a JetStream
 * server for each stack before its harness (e2e/harness-bus.ts), and hands the stack its address
 * as `DISPATCH_E2E_NATS_URLS`, which e2e/run-server.sh gives the server as its `NATS_URLS` and
 * e2e/fake-envoy.ts reads its frames from. A bus changes the server for every row of the run, so
 * that hook refuses a run that selects this project beside any other, and every project above
 * that would otherwise see its files ignores them (`busSpecPattern`).
 *
 * `default: false`, so a run that names no project holds no row of it, and `bun run e2e:bus`
 * names it; Desktop Chrome, the configuration `chromium` runs the rest of the suite in. `workers:
 * 1`, which is one stack and one bus: each row reads the frames of one fake listener, and two
 * rows on one stack would empty each other's frames as they empty each other's database.
 * `retries: 0`, against the one retry the run takes on CI: a delivery these rows read missing
 * once and present on a second attempt is a copy the outbox lost or sent late, which is the
 * defect they exist to find, and a retry would report it `flaky` and leave the run green.
 */
const busProjects = [
  {
    name: "chromium-bus",
    default: false,
    testMatch: busSpecPattern,
    use: { ...devices["Desktop Chrome"] },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/**
 * `--disable-partial-raster`, on both visual projects: Chromium then draws every tile it redraws
 * whole, rather than only the part of it a later paint invalidated. A tile drawn once and then
 * partly redrawn differs at the edges of what was redrawn from the same tile drawn whole, so with
 * partial raster on, one page at one layout came out in more than one rendering, depending on the
 * order its paints came in. The Inbox, shot 20 times in the visual image with its own fonts, came
 * out in two renderings in light, 7 and 13 times, and with the DevTools LayerTree domain on in the
 * one the committed baseline refused, 20 times of 20. Every difference was at x 832 or right of
 * it, which is the main column's left edge plus one 512 px tile, and main's build of that page
 * varied the same way on the other side of that edge. With the flag the same 20 shots gave one
 * rendering in light and one in dark, and the same two with LayerTree on.
 * The flag changes what is captured, not what is compared: the spec's comparison and its
 * tolerance are as before.
 */
const VISUAL_CAPTURE = { args: ["--disable-partial-raster"] };

/**
 * The containerised visual review: one row per page of `e2e/review-routes.ts`'s shot set, each
 * comparing that page against a committed baseline in light and in dark, and the pages a phone
 * width rearranges once more in that viewport (e2e/visual.e2e.ts).
 *
 * Both projects run that one spec and split its rows by the ` @phone` tag its phone rows carry,
 * the tag the suite already selects phone rows by (`phoneTagged` above): `visual-phone` greps
 * it and `visual` inverts it, so every row runs under exactly one project and reads the
 * baseline directory of that project alone. Each also names ` @phone-only` on its own side of
 * that split, so a phone row written here with that tag alone lands in `visual-phone` rather
 * than in both projects at once; no row of this spec carries it today.
 *
 * A baseline a person takes and a baseline CI compares must be the same rendering, so both
 * projects run inside the pinned Playwright image and nowhere else: `e2e/visual-run.sh` seeds on
 * the host, starts that container and runs exactly these two projects in it. A run outside the
 * container reaches the rows, and every one of them skips itself, because the host's browser
 * builds, fonts and GPU stack are not the image's and its shots would be a different rendering
 * of the same page (the skip and its message are in the spec).
 *
 * They are declared unconditionally, never behind the variable that turns the rows on.
 * `e2e/__tests__/row-configurations.test.ts` lists this config in a subprocess whose environment
 * is cut to `HOME`, `PATH` and `DISPATCH_E2E_PROCESSES`, so a project declared only when a
 * variable is set is invisible to that guard: its rows would never be checked for a duplicate
 * configuration while the test still read green.
 *
 * They sit after `aloneProjects` in a group of their own rather than among the parallel
 * projects, because `parallelProjects` above is the projects that run as wide as the run's own
 * workers and each of these caps its own workers at one, for the reason below.
 *
 * `workers: 1`, which Playwright takes per project: these rows compare images, and two of them
 * drawing at once on one machine is the contention that makes a comparison read a half-drawn
 * frame. `retries: 0`, against the one retry the run takes on CI, for a reason of their own: a
 * screenshot comparison that fails and then passes is a tolerance that is too tight or a page
 * that is not settled, and either one is the thing this layer exists to find, so it is reported
 * as a failure rather than as a flake.
 */
const visualProjects = [
  {
    name: "visual",
    testMatch: visualSpecs,
    grepInvert: phoneRowTagged,
    // A baseline is an input a person reads in a review, not an output of a row, so these files
    // live beside the suite at `e2e/__screenshots__/<project>/<route>-<scheme>.png` and are
    // committed - the one place in this suite a spec's file is not under `testInfo.outputPath()`.
    // The template carries no `{platform}` segment, which the
    // default template adds: every shot is taken in the one pinned Linux image, so the segment
    // would say the same thing on every file and in the name of each the route and the scheme
    // are what a reader is looking for.
    snapshotPathTemplate: "{testDir}/__screenshots__/{projectName}/{arg}{ext}",
    use: {
      ...devices["Desktop Chrome"],
      launchOptions: VISUAL_CAPTURE,
      // UTC: the zone the pinned image's Chromium drew every baseline in, named so that the day
      // the page heads its events with is the day `e2e/visual-seed.ts` keeps the corpus on
      // (e2e/visual-day.ts). Every context a row makes takes it, as it takes the viewport.
      timezoneId: "UTC",
      viewport: { height: 800, width: 1280 },
    },
    workers: 1,
    retries: 0,
  },
  {
    name: "visual-phone",
    testMatch: visualSpecs,
    grep: phoneRowTagged,
    snapshotPathTemplate: "{testDir}/__screenshots__/{projectName}/{arg}{ext}",
    use: {
      ...devices["iPhone 13"],
      browserName: "chromium" as const,
      launchOptions: VISUAL_CAPTURE,
      timezoneId: "UTC",
    },
    workers: 1,
    retries: 0,
  },
] satisfies Project[];

/**
 * The stubbed layer: a real browser against a recording of the API (e2e/stub/).
 *
 * It is declared unconditionally, like `visualProjects` above and for the same reason: the guard
 * that finds a row running twice in one configuration lists this config in a subprocess whose
 * environment is cut to `HOME`, `PATH` and `DISPATCH_E2E_PROCESSES`
 * (e2e/__tests__/row-configurations.test.ts), so a project declared only when a variable is set
 * would be invisible to it.
 *
 * Its origin is its own, a static file server over `web/dist` rather than a Dispatch server
 * (e2e/stub/origin.ts), which is also what gives it a configuration key of its own: `chromium`
 * runs the same engine at the same viewport, and the origin is what tells the two apart.
 *
 * `testIgnore: []` because this config's own `testIgnore` holds `stubSpecs`, to keep a project
 * that names neither selector from picking these rows up; a project's `testIgnore` replaces this
 * one's, so the empty array is what lets these rows reach the project that exists for them.
 *
 * Recording (`DISPATCH_E2E_STUB_RECORD=1`) is the one run where these rows meet the real stack:
 * the project takes the harness's base URL, the static server is not started, and each row writes
 * what it fetched (e2e/stub/stub-test.ts).
 *
 * `retries: 0` on both, for two reasons of this layer's own. On replay a stubbed row reaches
 * no server, no database and no fake: its answers come from a committed file, so a row that
 * fails once and passes once is not a flake to be retried past but a defect of the recording,
 * the page or the row, and the lane should say so. A recording run does reach the real
 * harness, and it takes no retry either, deliberately: it is the run that writes what every
 * later replay reads, so a row that only passed on a second attempt would commit whatever
 * that attempt happened to fetch. And the dead-recording guard
 * (`deadRecordingGuard`, e2e/stub/stub-test.ts) would otherwise be retried away: measured in
 * this issue's pod, Playwright re-runs a row that called `test.skip` without running its
 * fixtures at all, so the guard's refusal is raised on the first attempt and never on the
 * retry, and the run reports the row flaky and exits 0.
 */
const stubProjects = [
  {
    name: "stub",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grepInvert: phoneOnlyTagged,
    use: {
      ...devices["Desktop Chrome"],
      baseURL: stub.recording ? baseUrl : stubOrigin(),
    },
  },
  // The phone half, which `iphone` is to `chromium`, and exactly that: `stub` runs every stub
  // row as `chromium` runs every row of the suite, and this one greps the `@phone` tag as
  // `iphone` does. `stub` does **not** invert the tag, which it did until a review read the
  // three rows that cost: a `@phone` row that `chromium` ran at the desktop width lost that
  // case in the move, and a moved row has to assert what it asserted before. A row that is a
  // phone row alone carries ` @phone-only` beside its `@phone`, which this project greps and
  // `stub` inverts - the second tag, and not the first, is the one a desktop project may
  // invert. Those rows used to say it in their own bodies instead, with a `test.skip` against
  // `testInfo.project.name`, so `stub` scheduled a row it was never going to run.
  {
    name: "stub-phone",
    retries: 0,
    testMatch: stubSpecs,
    testIgnore: [],
    grep: phoneRowTagged,
    use: {
      ...devices["iPhone 13"],
      browserName: "chromium" as const,
      baseURL: stub.recording ? baseUrl : stubOrigin(),
    },
  },
] satisfies Project[];

export default defineConfig({
  testDir: ".",
  testMatch: /.*\.e2e\.ts/,
  // The projects below that name no `testIgnore` of their own inherit this one. `stubSpecs` is
  // here so that a project which names neither selector never picks a stubbed row up: the `stub`
  // project names `testIgnore: []`, which is what lets those rows reach it.
  testIgnore: harnessProcessCount === 1 ? [multiprocessSpecs, stubSpecs] : [stubSpecs],
  outputDir: "test-results",
  // Every row is independent: it empties its stack's database and fake listeners itself
  // (e2e/seed.ts), and a worker never runs two rows at once, so rows of one file may run in
  // different stacks. A file whose rows must run in order says so itself, with
  // `test.describe.configure({ mode: "serial" })` and the reason.
  fullyParallel: true,
  // One worker by default, where Playwright's own default is half the machine's cores. A worker
  // costs a whole stack - a Postgres, a Go server and three to six fake listeners
  // (e2e/harness-pool.ts) - so a 16-core workstation would otherwise start eight of them before
  // its first row. CI names its own `--workers`, which `globalSetup` reads as `config.workers`
  // and starts that many stacks for.
  workers: 1,
  // One retry on CI, none locally. A row that fails once and passes on the retry is reported
  // `flaky` rather than failed, which is what the merged report of the dispatch-browser lane
  // publishes its flake rate from. Locally a retry would hide a failure the developer is looking
  // at, and `bun run e2e` is read as pass or fail. This is the value of every project that sets
  // none of its own: the three `-alone` projects, `chromium-bus`, the two `visual` ones, the two
  // stubbed ones and the multiprocess one each set `retries: 0`, each for a reason its own
  // comment gives.
  retries: process.env.CI ? 1 : 0,
  // `failure-reporter.ts` writes nothing and prints nothing, and is the one way `globalTeardown`
  // learns how this run's rows ended, which is what decides whether its stack logs are kept
  // (e2e/run-outcome.ts says why no other way reaches it). It is in every run that takes this
  // list - and a `--reporter` on the command line REPLACES this list rather than adding to it,
  // which is why a run given one keeps its logs whatever it did, and why
  // .github/scripts/dispatch-browser-shard-suite.sh and dispatch-browser-alone-suite.sh name
  // this file in theirs. `shard-reporter.ts` does nothing in a run without `--shard`, and in one
  // with it places the rows on the legs by measured row time in place of Playwright's split by
  // count (e2e/shard-split.ts says why), so a local `--shard` run holds the rows the CI leg of
  // that number holds; the shard job names it in its own list for the same reason as above. With
  // E2E_MEASURE_FILE set, the timing fixture's reporter writes one row per test beside the list
  // reporter's own output (e2e/measure-reporter.ts); without it the run is untouched.
  reporter: [
    ["list"],
    [fileURLToPath(new URL("./failure-reporter.ts", import.meta.url))],
    [fileURLToPath(new URL("./shard-reporter.ts", import.meta.url))],
    ...(measuring
      ? [[fileURLToPath(new URL("./measure-reporter.ts", import.meta.url))] as const]
      : []),
  ] satisfies ReporterDescription[],
  timeout: testTimeout,
  expect: { timeout: expectTimeout },
  use: {
    ...devices["Desktop Chrome"],
    actionTimeout,
    baseURL: baseUrl,
    headless: true,
    // One value for both runs. `retain-on-first-failure` records the first attempt and keeps it
    // when that attempt failed (`mode === "retain-on-first-failure" && this._testInfo.retry
    // === 0`, node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/worker/
    // workerProcessEntry.js:554), so a flaky row carries the trace of the attempt that failed,
    // which is the one that explains it. `on-first-retry` records on the retry alone (:550,
    // `retry === 1`), and a row is flaky exactly when its retry passed, so that mode would keep
    // a trace of a green run and leave the failure none. Locally, with `retries: 0`, the first
    // attempt is the only attempt, so this is the `retain-on-failure` the suite had before.
    //
    // The trace records every action, the console and the sources, and leaves out three things:
    // the screencast, a stream of JPEG frames of the page (`screenshots: false`), the DOM snapshot
    // Playwright takes before and after each action (`snapshots: false`), and the network, which
    // Playwright 1.64.1 records only beside the DOM snapshots (its tracing starts the HAR tracer
    // `if (options.snapshotDom)`, node_modules/.bun/playwright-core@1.64.1/node_modules/
    // playwright-core/lib/coreBundle.js:26932-26933). So a failed row's trace lists what the row
    // did with no view of the page and no request; the `screenshot` below is the page's view. A
    // trace is recorded on every first attempt and kept for the few that fail, so
    // what recording costs, every row pays, and the shard machines are CPU-bound, so that CPU is
    // the lane's machine time. The screencast: inbox.e2e.ts's 28 rows in the chromium project, on
    // one worker in an issue pod at a8a344b7, took 450 s with the screencast, 379 s without it and
    // 357 s with no trace at all, and the browser's CPU went from 73 s to 31 s, Playwright's own
    // processes from 83 s to 55 s. The DOM snapshots: the 46 rows of inbox.e2e.ts, board.e2e.ts and
    // issue-page-q.e2e.ts in the chromium project, on 3 workers on the tree of 1fe87cb2, took
    // 145.8 s and 157.0 s of row time, summed over the rows, in two rounds with the snapshots, and
    // 138.4 s and 139.1 s without them.
    //
    // Playwright 1.64.1 applies one `snapshots` value to every attempt it records, so recording
    // DOM snapshots on a retry alone would take a fixture of our own, and the suite has none. A
    // trace with the DOM and the network comes from a local run of the row with `snapshots: true`
    // set here, from packages/dispatch: `bunx playwright test --config e2e/playwright.config.ts
    // --project=<project> e2e/<file>:<line> --retries=0 --trace on`. `--trace on` alone, without
    // that edit, replaces this option's mode and keeps the rest of it
    // (node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/common/index.js:583-585).
    //
    // Recording every first attempt leaves each worker's trace files in its artifacts directory
    // (`<outputDir>/.playwright-artifacts-<n>/traces`) until the worker exits, with no screencast
    // frames among them (`screenshots: false`). Playwright 1.64.1's runner removed them before it
    // let the worker's stop end, and timed that wait by heartbeats of a worker that had already
    // exited, so a slow disk printed "worker-<n> process did not exit within 300000ms after stop"
    // for a worker that had exited. patches/playwright@1.64.1.patch removes them in the background
    // instead, and e2e/__tests__/playwright-worker-exit.test.ts holds that.
    trace: {
      mode: "retain-on-first-failure",
      screenshots: false,
      snapshots: false,
      sources: true,
    },
    // The one picture of the page when a row fails: the trace above records neither screencast
    // frames (`screenshots: false`) nor DOM snapshots (`snapshots: false`). Each time a context
    // closes during a row, Playwright 1.64.1 takes a temporary picture of every page still open
    // in it, and keeps those pictures only when the row failed (`captureTemporary` and
    // `persistTemporary`, node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/
    // index.js:585-600); a failed row's pages still open when its function ends are pictured
    // then. So a passing row still pays one picture for each page open at each context's close,
    // and keeps none of them.
    screenshot: "only-on-failure",
  },
  // Starts this run's stacks and checks each of them before any row (e2e/global-setup.ts), and
  // stops them afterwards (e2e/global-teardown.ts). Both hooks are declared for every run,
  // including the two that start nothing - the stubbed layer alone, and a run against servers a
  // person started - because that decision is the hook's own, which is where a reader now finds
  // it. A deployed run starts a stack of the fakes alone, and the hook says why.
  globalSetup: fileURLToPath(new URL("./global-setup.ts", import.meta.url)),
  globalTeardown: fileURLToPath(new URL("./global-teardown.ts", import.meta.url)),
  // The one server this config declares itself, and it serves files: the built SPA, for the
  // stubbed layer's own origin (e2e/stub/static-server.ts). The harness is the pool's, which
  // `globalSetup` starts (e2e/harness-pool.ts).
  //
  // It is declared for a run that holds a stubbed row and for no other (e2e/stub/selection.ts
  // says which runs those are and why the question has to be asked at all).
  //
  // `reuseExistingServer: false`, deliberately, and it is the one thing that makes the fixed
  // port safe. The port has to be fixed because Playwright polls a URL before the command it
  // starts exists; reusing whatever answers it would let a second checkout on one machine
  // replay this one's rows against that one's `web/dist`, silently, since the probe only asks
  // for a document every build serves. Refusing instead makes the collision a message:
  // Playwright says the port is in use and names it, and `DISPATCH_E2E_STUB_PORT` moves this
  // run off it.
  webServer:
    !stub.holdsStubRow || stub.recording
      ? undefined
      : {
          command: "bun e2e/stub/static-server.ts",
          // Playwright runs a `webServer` command in the config's own directory, and every
          // command of this package is written from the package root, as `package.json`'s
          // scripts are.
          cwd: fileURLToPath(new URL("..", import.meta.url)),
          reuseExistingServer: false,
          stdout: "pipe",
          timeout: 60_000,
          url: `${stubOrigin()}/index.html`,
        },
  // A deployed run (`PLAYWRIGHT_BASE_URL`, `bun run e2e:deployed`) gets no stub project at
  // all: the stubbed layer replays a recording against a build this checkout made, so against
  // a deployed server it would prove nothing about either, and `e2e:deployed` names no project
  // and builds no `web/dist` to serve. `stub.declared` is that answer, and `holdsStubRow`
  // above is built on the same one, so a server can never start for a project this list leaves
  // out, nor a project be declared with no server to answer it.
  projects:
    harnessProcessCount === 2
      ? multiprocessProjects
      : [
          ...parallelProjects,
          ...aloneProjects,
          ...busProjects,
          // Both are declared in every run, as their comment says.
          ...visualProjects,
          ...(stub.declared ? stubProjects : []),
        ],
});
