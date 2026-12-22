/** The creation hold's screens, taken for the owner before the merge: a list a person makes in a
 *  requirement, a check, a plan task, a reading under a decision and a reading under an answered
 *  ask; and the status corner's line, the kept-edit notice and the kept-edit panel under a named
 *  Legion daemon that has not told Dispatch it reads lists, and under one that declared N and then
 *  made no request for more than two declaration periods. Beside them, as evidence the owner is
 *  not sent, the line and the notice while the roll holds creation, while a named daemon declares
 *  below N and while a daemon of a project the reader cannot see holds it, and the line while the
 *  hold cannot be read: a page's frame that meets a failed read is closed busy, not refused
 *  (internal/dispatch/docs/creation_hold_socket.go), so that cause has no notice.
 *
 *  Each screen is the viewport, a PNG named `send-*` or `evidence-*` in the row's output
 *  directory under `creation-screens/`, taken once the page shows what `creation-hold-words.ts`
 *  says of that state. The row runs on case 8's setup (`Case8`, e2e/creation-hold-daemons.ts):
 *  both processes on a 60 s declaration period, the projects HOLD, D1 (which bob cannot see), D2
 *  and D3, and each daemon's requests made with its own broker token.
 *
 *  @stack real the document page on two Dispatch processes, whose creation hold reads the named
 *  Legion daemons' declarations and the registry of live server processes */
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import {
  creationHoldWords,
  type HoldingShown,
  type HoldingState,
  heldEditWords,
} from "../web/src/features/doc/creation-hold-words";
import { createIssue } from "./api";
import { builtSchemaVersion } from "./block-schema";
import { creationScreensVariable } from "./configurations";
import { answerAndAddReadings, withoutAskReadings } from "./content-shapes-corpus";
import {
  admissionWord,
  below,
  Case8,
  connectionStatus,
  D1,
  D2,
  D3,
  DOC_PROJECT,
  type DocumentPage,
  failHoldRead,
  held,
  holdLine,
  holdRecheck,
  lapsed,
  listPastTheEditor,
  N,
  nameDaemon,
  none,
  PERIOD_MS,
  REQUIRED,
  releaseRecheck,
  seededDocument,
  typeListMarker,
  unnameDaemon,
} from "./creation-hold-daemons";
import { HELD_BY_THE_ROLL, openSpecOn } from "./creation-hold-pages";
import { admittedSocket, lastSocket, storedMarkdown } from "./document-checks";
import { documentEditor, placeCaret } from "./editor";
import { keptEditsPanel } from "./kept-edits";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Page, test } from "./test";

test.skip(
  process.env[creationScreensVariable] !== "1",
  "the creation hold's screens run only where the command names their project: " +
    "`bun run e2e:multiprocess -- --project=creation-screens`"
);

/** A typed block a list is made in: its block id, the noun its words name it by, and its screen. */
interface Place {
  readonly id: string;
  readonly noun: string;
  readonly screen: string;
}

const PLACES: readonly Place[] = [
  { id: "r-lists", noun: "requirement", screen: "send-01-list-in-a-requirement" },
  { id: "c-lists", noun: "check", screen: "send-02-list-in-a-check" },
  { id: "t-lists", noun: "plan task", screen: "send-03-list-in-a-plan-task" },
  {
    id: "g-lists",
    noun: "reading under the decision",
    screen: "send-04-list-in-a-reading-under-a-decision",
  },
  {
    id: "h-lists",
    noun: "reading under the answered ask",
    screen: "send-05-list-in-a-reading-under-an-answered-ask",
  },
];

/** The paragraph a place holds before its lists. */
function leadOf(noun: string): string {
  return `The ${noun} before its lists.`;
}

/** An issue's spec holding each place, the reading under the ask among them. */
const LISTS_SPEC = [
  "Lists in the typed blocks.",
  `:::requirement{#r-lists}\n${leadOf("requirement")}\n:::`,
  `:::check{#c-lists}\n${leadOf("check")}\n:::`,
  `:::plan_task{#t-lists}\n${leadOf("plan task")}\n:::`,
  `::::decision{#d-lists}\nWe chose to read lists.\n\n:::reading{#g-lists}\n${leadOf("reading under the decision")}\n:::\n::::`,
  `::::ask{#q-lists urgency="med" multiple="false"}\nWhich lists does a reading hold?\n\n- Bullets\n- Numbers\n\n:::reading{#h-lists}\n${leadOf("reading under the answered ask")}\n:::\n::::`,
  "The end of the lists.",
].join("\n\n");

/** What a person types in each place, each list by its own marker. */
const LISTS = [
  { items: ["A bullet item", "A second bullet item"], marker: "- " },
  { items: ["An ordered item", "A second ordered item"], marker: "1. " },
  { items: ["A task item"], marker: "- [ ] " },
] as const;

const ITEM_COUNT = LISTS.reduce((count, { items }) => count + items.length, 0);

/** The hold the page shows while its read failed. */
const UNREAD: HoldingState = { state: "unread" };

/** The commit of the stand-in for a process of the release before, by which it is removed. */
const RELEASE_BEFORE = "creation-screens-release-before";

let current: Case8 | undefined;

test.afterEach(async () => {
  const ending = current;
  current = undefined;
  await ending?.end();
});

/** Types each list of `LISTS` into a new paragraph after the place's lead. */
async function typeLists(page: Page, place: Place): Promise<void> {
  await placeCaret(page, "after", leadOf(place.noun));
  await page.keyboard.press("Enter");
  for (const { items, marker } of LISTS) {
    await page.keyboard.type(marker);
    for (const item of items) {
      await page.keyboard.type(`${item} in the ${place.noun}`);
      await page.keyboard.press("Enter");
    }
    // An Enter in the empty item the last Enter made ends the list, as it does in a decision.
    await page.keyboard.press("Enter");
  }
}

/** Types `- ` in the page's requirement, in a document that holds no list, and waits until the
 *  editor declines it with the line `shown` gives. */
async function declined(person: DocumentPage, shown: HoldingState): Promise<void> {
  await expect(documentEditor(person.page), "the page is admitted writable").toHaveAttribute(
    "contenteditable",
    "true"
  );
  await typeListMarker(person);
  await expect(holdLine(person.page)).toHaveText(creationHoldWords(shown));
}

/** Sends a list in the page's requirement past its editor, as a shared Redo of a list made while
 *  creation was allowed sends one, and waits until the connection's notice says the words of the
 *  edit the refusal of `shown` kept. */
async function kept(person: DocumentPage, shown: HoldingShown): Promise<void> {
  await listPastTheEditor(person, "r1", "A list the hold refused.");
  await expect(connectionStatus(person.page)).toContainText(heldEditWords(shown));
  await connectionStatus(person.page).scrollIntoViewIfNeeded();
}

/** Reloads the page and opens the panel its document links to, which groups the kept edit under
 *  the words of `shown`. */
async function keptPanel(person: DocumentPage, shown: HoldingShown): Promise<void> {
  const last = lastSocket(person.transport);
  await person.page.reload();
  person.socket = await admittedSocket(person.transport, last);
  await expect(documentEditor(person.page)).toContainText(REQUIRED);
  await person.page.getByTestId("kept-edits-link").click();
  await expect(
    keptEditsPanel(person.page).getByRole("heading", { level: 2, name: heldEditWords(shown) })
  ).toBeVisible();
}

/** Registers a live process of the release before this one, as a rolling deploy leaves one live.
 *  The hold reads the roll from the registry alone, as a live process below this build's schema
 *  version (internal/dispatch/creationhold), so the stand-in is a row at the version below, live
 *  for an hour, as Go's rows of the hold register one (api/creation_hold_test.go). Its owner-lock
 *  protocol and Legion intake are A's: the database refuses a row at owner-lock protocol 0, and a
 *  row at intake 0 reads to the Legion intake as an earlier build's. */
async function registerReleaseBefore(): Promise<void> {
  const added = await sql(
    `with added as (
       insert into server_processes (instance, commit, embedder_identity, file_store,
         owner_lock_protocol, legion_state_intake, schema_version, schema_creatable, heartbeat_at)
       select gen_random_uuid(), ${sqlLiteral(RELEASE_BEFORE)}, embedder_identity, file_store,
         owner_lock_protocol, legion_state_intake, ${builtSchemaVersion - 1},
         ${builtSchemaVersion - 1}, now() + interval '1 hour'
       from server_processes where schema_version = ${builtSchemaVersion}
       order by started_at desc limit 1
       returning 1)
     select count(*) from added`
  );
  expect(added, "a process of the release before is registered").toBe("1");
}

async function removeReleaseBefore(): Promise<void> {
  await sql(`delete from server_processes where commit = ${sqlLiteral(RELEASE_BEFORE)}`);
}

// SLOW(>=2s): two processes started again, a list typed in five blocks, seven pages, and a silence
// of more than two declaration periods.
test("the creation screens: a list in each typed block, and the hold's line, notice and panel under each cause", async ({
  browser,
}, testInfo) => {
  test.setTimeout(10 * 60_000);
  const out = testInfo.outputPath("creation-screens");
  const taken: string[] = [];

  /** Saves the viewport of `page` as `name`, with the pointer off every control so no hover state
   *  stands in the screen. */
  async function shoot(page: Page, name: string): Promise<void> {
    await page.mouse.move(1, 1);
    await page.screenshot({
      animations: "disabled",
      caret: "hide",
      path: join(out, `${name}.png`),
    });
    taken.push(name);
  }

  current = await Case8.start();
  const c = current;
  // D3 declares N and then makes no request, with its project not yet named, so its silence runs
  // beside the steps before the last, whose lines a named D3 would join once it lapsed: Dispatch
  // records a daemon's declaration whether or not its project is named (creationhold.Record).
  const d3 = await c.daemon(D3);
  d3.renewing = false;
  await d3.request(N);

  await test.step("a list in each typed block", async () => {
    const spec = withoutAskReadings(LISTS_SPEC);
    const issue = await createIssue({
      force: true,
      project: DOC_PROJECT,
      spec: spec.markdown,
      title: "Lists in the typed blocks",
    });
    await answerAndAddReadings(issue.key, issue.primary_artifact_id, spec.readings);
    const { context, page } = await openSpecOn(browser, "a", issue.key, "The end of the lists.");
    for (const place of PLACES) {
      await typeLists(page, place);
      const block = documentEditor(page).locator(`[data-block-id="${place.id}"]`);
      await expect(
        block.locator("li"),
        `the editor made each list in the ${place.noun}`
      ).toHaveCount(ITEM_COUNT);
      await expect
        .poll(() => storedMarkdown(issue.primary_artifact_id))
        .toContain(`A task item in the ${place.noun}`);
      await block.evaluate((element) => element.scrollIntoView({ block: "center" }));
      await shoot(page, place.screen);
    }
    await context.close();
  });

  await test.step("the roll", async () => {
    const document = await seededDocument("The roll's document");
    await registerReleaseBefore();
    try {
      const alice = await c.open(browser, "alice", "a", document);
      expect(admissionWord(alice.transport, alice.socket)).toEqual(HELD_BY_THE_ROLL);
      await declined(alice, HELD_BY_THE_ROLL);
      await shoot(alice.page, "evidence-01-roll-line");
      await kept(alice, HELD_BY_THE_ROLL);
      await shoot(alice.page, "evidence-02-roll-notice");
      await alice.context.close();
    } finally {
      await removeReleaseBefore();
    }
  });

  await test.step("a named daemon that has not told Dispatch it reads lists", async () => {
    const document = await seededDocument("The untold daemon's document");
    await nameDaemon(D2);
    const shown = held([none(D2)]);
    const alice = await c.open(browser, "alice", "a", document);
    expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
    await declined(alice, shown);
    await shoot(alice.page, "send-06-untold-line");
    await kept(alice, shown);
    await shoot(alice.page, "send-07-untold-notice");
    await keptPanel(alice, shown);
    await shoot(alice.page, "send-08-untold-panel");
    await alice.context.close();
    await unnameDaemon(D2);
  });

  await test.step("a named daemon below N", async () => {
    const document = await seededDocument("The daemon below N's document");
    await nameDaemon(D1);
    await (await c.daemon(D1)).request(N - 1);
    const shown = held([below(D1, N - 1)]);
    const alice = await c.open(browser, "alice", "a", document);
    expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
    await declined(alice, shown);
    await shoot(alice.page, "evidence-03-below-line");
    await kept(alice, shown);
    await shoot(alice.page, "evidence-04-below-notice");
    await alice.context.close();
  });

  await test.step("a daemon of a project the reader cannot see", async () => {
    const document = await seededDocument("The hidden daemon's document");
    const shown = held([], true);
    const bob = await c.open(browser, "bob", "a", document);
    expect(admissionWord(bob.transport, bob.socket)).toEqual(shown);
    await declined(bob, shown);
    await shoot(bob.page, "evidence-05-hidden-line");
    await kept(bob, shown);
    await shoot(bob.page, "evidence-06-hidden-notice");
    await bob.context.close();
  });

  await test.step("the hold unread", async () => {
    const document = await seededDocument("The unread hold's document");
    // A's re-check reads the hold too, so it is held while the failed read waits for the page.
    await holdRecheck("a");
    try {
      await failHoldRead("a", "declarations");
      const alice = await c.open(browser, "alice", "a", document);
      expect(admissionWord(alice.transport, alice.socket)).toEqual(UNREAD);
      await declined(alice, UNREAD);
      await shoot(alice.page, "evidence-07-unread-line");
      await alice.context.close();
    } finally {
      await releaseRecheck("a");
    }
    await unnameDaemon(D1);
  });

  await test.step("a named daemon at N silent for more than two periods", async () => {
    const document = await seededDocument("The silent daemon's document");
    // D3 made its one request as the row began: the screen's claim is a silence of more than two
    // declaration periods, which nothing but the clock tells has passed.
    await sleep(Math.max(0, d3.answeredAt + 2 * PERIOD_MS + 1_000 - Date.now()));
    await nameDaemon(D3);
    const shown = held([lapsed(D3)]);
    const alice = await c.open(browser, "alice", "a", document);
    expect(admissionWord(alice.transport, alice.socket)).toEqual(shown);
    await declined(alice, shown);
    await shoot(alice.page, "send-09-silent-line");
    await kept(alice, shown);
    await shoot(alice.page, "send-10-silent-notice");
    await keptPanel(alice, shown);
    await shoot(alice.page, "send-11-silent-panel");
    await alice.context.close();
  });

  console.log(`creation-screens: ${taken.length} screens in ${out}`);
});
