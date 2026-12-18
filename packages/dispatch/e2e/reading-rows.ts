import {
  DISPATCH_READING_FORMS,
  DISPATCH_READING_MATH_FORMS,
  DISPATCH_READING_SURFACES,
  type DispatchReadingForm,
  type DispatchReadingMathForm,
} from "@legion/contracts";
import { expect, type Locator, test } from "@playwright/test";

import {
  READING_MATH_LINE,
  READING_MATH_SOURCES,
  READING_MATH_TEXT,
} from "../web/src/__tests__/reading-math";
import type { Issue } from "../web/src/api/types";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  dashboardOrigin,
  getDocumentQuestions,
} from "./api";
import { expectStatusMark, issueReferenceName } from "./reference-surfaces";
import { sessionIds } from "./session-ids";

export { READING_MATH_LINE, READING_MATH_SOURCES, READING_MATH_TEXT };

/**
 * The reading list's walk: each rendered row of
 * `DISPATCH_READING_SURFACES` has a driver, a row of a `reading-*.e2e.ts` spec titled with the
 * row's own id followed by a colon, that reaches the surface the way the row says and reads
 * there a stored text holding each form a text names a node by (`DISPATCH_READING_FORMS`): an
 * issue key written bare, a `dispatch://` address, a URL of this dashboard, a question block's
 * `#id`, an address whose item id is written short, a picked party, and a link whose words its
 * author wrote (`readingText`). Each must draw through the one renderer: the three issue forms
 * as the issue's status mark and its key, its title in its accessible name, the other three as
 * their node's current name, the worded link as its issue's status mark and its author's words,
 * each opening its node where the host allows a link, and none left as the characters written
 * (R6, R8).
 *
 * A row says in the list which forms its surface cannot carry, and why (`cannotCarry`): a
 * surface whose text is no record, or is a record that belongs to no document, carries no
 * question id, since a `#id` is read against the document the text's own record belongs to.
 * The world reads that from the row its driver's title names, so the text a driver stores holds
 * every form its surface carries and no other.
 *
 * `e2e/__tests__/reading-walk.test.ts` is the gate: it reads Playwright's own listing of the
 * reading specs and fails on a rendered row with no driver, two drivers for one row, a driver
 * for a row the list does not hold or does not render, a driver Playwright would skip, a
 * rendered row that is no record and does not say it carries no question id, or a row that
 * names a form it cannot carry and not why. A row the list excludes carries its reason, which
 * the dashboard's own source test holds (`features/refs/surface-lists.test.ts`).
 *
 * Each world spec seeds this world in its own rows (`seedReadingWorld`), writes `readingText`
 * into the record its surface shows, and reads it with `expectReadsReferences`.
 */

/** The live session the text names as a party, with the title its name reads as. */
export const READING_SESSION_ID = sessionIds.tester;
export const READING_SESSION_TITLE = "Reading tester";
export const READING_SESSION_REFERENCE = `dispatch://agent/${READING_SESSION_ID}`;

/** The words the text writes for the party: the name the picker wrote when the party was picked,
 *  which the session no longer holds. A surface that drew a mention as its author's words would
 *  show these, so a surface that shows `READING_SESSION_TITLE` instead has read the party's
 *  current name (R8). */
const READING_SESSION_PICKED_NAME = "Old reading name";

/** The word every reading text opens with, which no title of the world holds: the word the
 *  search palette's rows search for, so their hits are the records holding the text. */
export const READING_LEAD = "Compare";

/** The words the text's worded link writes for the host: a link a person worded keeps those
 *  words, so a surface that showed the host's title instead would have read it as a bare
 *  address (R8). No title of the world holds them. */
const WORDED_LINK_WORDS = "kept words";

/** The id of the question block the text names as `#<id>`, and what that question asks, which
 *  is what a reference to its ask reads as. */
const READING_QUESTION_ID = "q1";
const READING_QUESTION = "Which reading goes first?";

/** What the comment the text names by a short id says, which is what a reference to it reads
 *  as. */
const READING_COMMENT = "The cache warms at start-up.";

/** How many characters of an id the text writes short: the fewest the server resolves
 *  (`e2e/prefix-links.e2e.ts`). */
const SHORT_ID = 8;

const readingSession: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/reading",
  machine_id: "box-reading",
  roles: ["reading-reviewer"],
  session_id: READING_SESSION_ID,
  title: READING_SESSION_TITLE,
};

/** The issues and records the text names, the issue that hosts what a world writes, and the
 *  forms the driven row's surface carries. */
export interface ReadingWorld {
  /** CORE-1, where a world writes the records it reads, and the node the worded link names,
   *  which no other form names. Its spec declares the question block. */
  readonly host: Issue;
  /** CORE-2, named by its bare key. */
  readonly keyed: Issue;
  /** CORE-3, named by its `dispatch://` address. */
  readonly addressed: Issue;
  /** CORE-4, named by its URL on this dashboard. */
  readonly linked: Issue;
  /** The address of the ask the question block settled into, in the document the driven
   *  record's `#id` is read against: the host's spec, until `scopedTo` names another. */
  readonly question: string;
  /** The address of CORE-2's comment, which the text writes with its id cut short. */
  readonly shortened: string;
  /** The forms the driven row's surface carries, in the order the text writes them. */
  readonly forms: readonly DispatchReadingForm[];
  /** The math forms the driven row's surface carries. The text writes all three whatever the
   *  surface carries, so a surface that shows one line of it is held to showing nothing of the
   *  ones it cannot carry (`expectReadsMath`). */
  readonly math: readonly DispatchReadingMathForm[];
}

/** The four keys the world makes, in the order it makes them; the seeding refuses any other. */
const KEYS = ["CORE-1", "CORE-2", "CORE-3", "CORE-4"] as const;

/** The `:::ask` block that declares the question the text names. A record's `#id` is read
 *  against one document - an issue's spec for its comments, asks and messages, the document a
 *  comment or an ask is anchored to, a document's own text (`refs.ScopeOf`) - so a driver whose
 *  record belongs to a document of its own writes this block into it and takes its world
 *  through `scopedTo`. */
export function readingQuestionBlock(): string {
  return `:::ask{#${READING_QUESTION_ID} urgency="med" multiple="false"}\n${READING_QUESTION}\n\n- Yes\n- No\n:::`;
}

/** The address of the ask the question block of document `artifactId` settled into, once the
 *  server has settled it: it indexes a block into its ask after the version holding it is
 *  written, and a page opened before that reads a `#id` that names nothing yet. */
async function settledQuestion(artifactId: string): Promise<string> {
  const read = async () =>
    ((await getDocumentQuestions(artifactId)).questions ?? []).find(
      (question) => question.block_id === READING_QUESTION_ID
    )?.reference ?? "";
  await expect
    .poll(read, { message: `the question block of ${artifactId} settles`, timeout: 60_000 })
    .not.toBe("");
  return read();
}

/** The forms the driven row's surface carries: every form but the ones its row of the list
 *  says it cannot (`cannotCarry`), or, for a driver of one of the row's arms, the ones that arm
 *  says it cannot. The row and the arm are the ones the running driver's title names before its
 *  colon (`<surface>:` or `<surface>/<arm>:`), which is the tie the gate holds every driver to. */
function carriedForms(): Pick<ReadingWorld, "forms" | "math"> {
  const { title } = test.info();
  const [, surface, armId] = /^([a-z0-9-]+)(?:\/([a-z0-9-]+))?:/u.exec(title) ?? [];
  const row = DISPATCH_READING_SURFACES.find((one) => one.surface === surface);
  const arm = armId === undefined ? undefined : row?.arms?.find((one) => one.arm === armId);
  if (row === undefined || (armId !== undefined && arm === undefined)) {
    throw new Error(
      `setup: "${title}" names no row of DISPATCH_READING_SURFACES, or no arm of one, before its colon`
    );
  }
  const uncarried: readonly string[] = (arm ?? row).cannotCarry?.forms ?? [];
  return {
    forms: DISPATCH_READING_FORMS.filter((form) => !uncarried.includes(form)),
    math: DISPATCH_READING_MATH_FORMS.filter((form) => !uncarried.includes(form)),
  };
}

/**
 * Seeds project CORE with the host, whose spec declares the question block, the three issues
 * the text names and the comment it names by a short id, and lists the session the text names
 * as a party. A row resets the database before it runs (`e2e/test.ts`), so every row that
 * reads the text seeds it first.
 */
export async function seedReadingWorld(): Promise<ReadingWorld> {
  const carried = carriedForms();
  await createProject({ key: "CORE", name: "Core" });
  await setLiveSessions([readingSession]);
  const host = await createIssue({
    project: "CORE",
    spec: `The reading host's spec.\n\n${readingQuestionBlock()}\n`,
    title: "Reading host",
  });
  const keyed = await createIssue({ project: "CORE", title: "Warm the cache" });
  const addressed = await createIssue({ project: "CORE", title: "Drain the queue" });
  const linked = await createIssue({ project: "CORE", title: "Ship the index" });
  const made = [host.key, keyed.key, addressed.key, linked.key];
  if (made.join() !== KEYS.join()) {
    throw new Error(`setup: the reading world made ${made.join(", ")}, not ${KEYS.join(", ")}`);
  }
  const comment = await createComment(keyed.key, { body: READING_COMMENT });
  return {
    ...carried,
    addressed,
    host,
    keyed,
    linked,
    question: await settledQuestion(host.primary_artifact_id),
    shortened: `dispatch://${keyed.key}/comment/${comment.id}`,
  };
}

/** `world` for a record whose `#id` is read against the document `artifactId` rather than the
 *  host's spec: the question is the one that document declares (`readingQuestionBlock`). */
export async function scopedTo(world: ReadingWorld, artifactId: string): Promise<ReadingWorld> {
  return { ...world, question: await settledQuestion(artifactId) };
}

/** One form: how the text writes it, the address of the node it names, that node's own name,
 *  what the form reads as in a line of text, the status whose mark it draws, its accessible
 *  name, the path it opens, and the characters a surface that did not read it would leave. */
export interface FormReading {
  readonly form: DispatchReadingForm;
  readonly written: string;
  readonly reference: string;
  /** An issue's title, the question an ask asks, a comment's words, a session's title. */
  readonly name: string;
  /** An issue as its key, a party as `@` and its name, a worded link as its words, a comment its
   *  address names as its citation, any other as its name. */
  readonly reads: string;
  /** The status of the issue whose mark the form draws before what it reads as: a form that
   *  names an issue, a worded link among them. */
  readonly status: string | undefined;
  /** The accessible name a bare issue reference carries, its key, its status's words and its
   *  title (`issueReferenceName`), since it draws no title; any other form is named by what it
   *  draws. */
  readonly label: string | undefined;
  readonly opens: string | RegExp;
  readonly unread: string | undefined;
}

function formReading(world: ReadingWorld, form: DispatchReadingForm): FormReading {
  const issue = (named: Issue) => ({
    form,
    label: issueReferenceName(named),
    name: named.title,
    opens: `/issues/${named.key}`,
    reads: named.key,
    reference: `dispatch://${named.key}`,
    status: named.status,
  });
  const other = { label: undefined, status: undefined };
  switch (form) {
    case "bare-key":
      // A key that was not read shows as itself, as a read one does: its mark and its name, which
      // holds the title, are what tell the two apart.
      return { ...issue(world.keyed), unread: undefined, written: world.keyed.key };
    case "address": {
      const written = `dispatch://${world.addressed.key}`;
      return { ...issue(world.addressed), unread: written, written };
    }
    case "dashboard-url":
      return {
        ...issue(world.linked),
        unread: dashboardOrigin,
        written: `${dashboardOrigin}/issues/${world.linked.key}`,
      };
    case "question-id": {
      const written = `#${READING_QUESTION_ID}`;
      // An ask opens on its issue's page or on its document's, each of which ends in its id.
      const ask = world.question.slice(world.question.lastIndexOf("/") + 1);
      return {
        ...other,
        form,
        name: READING_QUESTION,
        opens: new RegExp(`[/=]${ask}$`, "u"),
        reads: READING_QUESTION,
        reference: world.question,
        unread: written,
        written,
      };
    }
    case "short-id": {
      const id = world.shortened.slice(world.shortened.lastIndexOf("/") + 1);
      const prefix = id.slice(0, SHORT_ID);
      return {
        ...other,
        form,
        name: READING_COMMENT,
        opens: `/issues/${world.keyed.key}/comments/${id}`,
        // A comment's address reads as its citation, its author alice, who wrote it.
        reads: `${world.keyed.key} · comment by alice`,
        reference: world.shortened,
        unread: prefix,
        written: `dispatch://${world.keyed.key}/comment/${prefix}`,
      };
    }
    case "party":
      return {
        ...other,
        form,
        name: READING_SESSION_TITLE,
        opens: `/agents/${READING_SESSION_ID}/live`,
        reads: `@${READING_SESSION_TITLE}`,
        reference: READING_SESSION_REFERENCE,
        unread: READING_SESSION_PICKED_NAME,
        written: `[@${READING_SESSION_PICKED_NAME}](${READING_SESSION_REFERENCE})`,
      };
    case "worded-link":
      // The link's own words after the host's status mark, and not the host's key, which a
      // bare address would read as; its name is the mark's and the words'.
      return {
        ...issue(world.host),
        label: undefined,
        reads: WORDED_LINK_WORDS,
        unread: undefined,
        written: `[${WORDED_LINK_WORDS}](dispatch://${world.host.key})`,
      };
  }
}

/** Each of `forms` as the text writes it and as a surface must read it. A driver whose surface
 *  takes a text of its own shape reads these rather than `readingText`: a body that is its
 *  references and nothing else. */
export function formReadings(
  world: ReadingWorld,
  forms: readonly DispatchReadingForm[] = world.forms
): FormReading[] {
  return forms.map((form) => formReading(world, form));
}

const walkBlocks = READING_MATH_TEXT.split("\n\n");
if (walkBlocks.length !== 4) {
  throw new Error(`math-reading-walk holds ${walkBlocks.length} blocks, not the walk's four`);
}
const [MATH_LINE, DISPLAY_FORMULA, EQUATION_FORMULA, MATH_FENCE] = walkBlocks as [
  string,
  string,
  string,
  string,
];

/** The text's block forms, each in a paragraph of its own: everything after its first line. */
const MATH_BLOCKS = [DISPLAY_FORMULA, EQUATION_FORMULA, MATH_FENCE].join("\n\n");

const [INLINE_SOURCE] = READING_MATH_SOURCES["inline-formula"];

/** The text's line of forms: the lead word, the inline formula, then each form the driven row's
 *  surface carries, the party picked as the picker writes one, `[@<name>](<address>)`, under the
 *  name it held when it was picked (`READING_SESSION_PICKED_NAME`). The inline formula comes
 *  first, so every cut of the line that keeps a form keeps it. */
export function readingLine(
  world: ReadingWorld,
  forms: readonly DispatchReadingForm[] = world.forms
): string {
  const written = formReadings(world, forms).map((reading) => reading.written);
  return `${READING_LEAD} ${[`$${INLINE_SOURCE}$`, ...written].join(", ")}.`;
}

/** The text every driver stores: its line of forms (`readingLine`), then both display formulas
 *  and a fenced `math` block, each in a paragraph of its own. A first-line cut retains the inline
 *  formula and excludes every later block form. `forms` names fewer for a surface whose cut
 *  cannot hold every reference (`firstLineForms`). */
export function readingText(
  world: ReadingWorld,
  forms: readonly DispatchReadingForm[] = world.forms
): string {
  return [readingLine(world, forms), MATH_BLOCKS].join("\n\n");
}

/** `text` as one block quote, which an item's body holds as one top-level block. */
function quoted(text: string): string {
  return text
    .split("\n")
    .map((line) => (line === "" ? ">" : `> ${line}`))
    .join("\n");
}

/** `readingText(world, forms)` as one block quote: a comment holding it cites what its forms name
 *  from one top-level block that holds every math form, and a backlink's excerpt of a comment is
 *  the stored excerpt of the block that cites (`refs.BlockExcerpt`). */
export function quotedReadingText(
  world: ReadingWorld,
  forms: readonly DispatchReadingForm[]
): string {
  return quoted(readingText(world, forms));
}

/** One record whose cut starts or ends inside a math form, and what a host showing the cut shows. */
export interface CutRecord {
  readonly text: string;
  readonly cut: CutReading;
}

/** Records whose first line opens a block form, each holding every form: that block, the other
 *  block forms, then the line holding the inline formula. A host that shows a record's first
 *  line, as the server cuts it, receives the opener alone, which the server reads as the base
 *  grammar does (`$$` as text, ```` ```math ```` as an empty code block), so no formula and none
 *  of a formula's source shows, on either Dispatch. */
export function blockOpeningRecords(world: ReadingWorld): readonly CutRecord[] {
  const line = readingLine(world, []);
  return [
    {
      cut: { intact: [], ordinary: "$$", shows: "$$" },
      text: `${MATH_BLOCKS}\n\n${line}`,
    },
    {
      cut: { intact: [], ordinary: "", shows: "" },
      text: `${MATH_FENCE}\n\n${DISPLAY_FORMULA}\n\n${EQUATION_FORMULA}\n\n${line}`,
    },
  ];
}

/** How many characters the server keeps of a record's first line, where a surface shows that
 *  line rather than the record (`refs.FirstLine`): a thread's subject. */
const FIRST_LINE_CHARACTERS = 160;

/** The forms the driven row's surface carries, in as few groups as each make a text a first
 *  line holds whole: what a driver writes one record apiece for where its surface shows the
 *  head the server cut of a record's first line. The cut leaves out whole a reference it would
 *  cross, and no one line of that length holds every form, so such a surface is held to
 *  every form over as many records as it takes. */
export function firstLineForms(
  world: ReadingWorld,
  max = FIRST_LINE_CHARACTERS
): DispatchReadingForm[][] {
  return formGroups(world, (forms) => [...readingLine(world, forms)].length <= max);
}

/** The forms the driven row's surface carries, in as few groups as each make a text `fits`
 *  takes, every group holding `always` beside its own: what a driver writes one record apiece for
 *  where its surface shows a cut too short for a text of every form. */
export function formGroups(
  world: ReadingWorld,
  fits: (forms: readonly DispatchReadingForm[]) => boolean,
  always: readonly DispatchReadingForm[] = []
): DispatchReadingForm[][] {
  const groups: DispatchReadingForm[][] = [];
  for (const form of world.forms.filter((one) => !always.includes(one))) {
    const last = groups.at(-1);
    if (last !== undefined && fits([...last, form])) {
      last.push(form);
      continue;
    }
    if (!fits([...always, form])) {
      throw new Error(`setup: no record the cut holds whole takes the ${form} form`);
    }
    groups.push([...always, form]);
  }
  return groups;
}

/** How many characters of a block form's source the head of a block-cut record keeps. */
const KEPT_OF_SOURCE = 3;

/**
 * Three records, each one block quote, whose head cut to `runes` runes, as `refs.BlockExcerpt`
 * cuts a citing block, ends inside a formula: one inside the first display formula's source and
 * one inside the fenced block's source, each keeping its first `KEPT_OF_SOURCE` characters, and
 * one inside the inline formula's source, keeping its first character. Each opens with `opener` -
 * the address a backlink needs - and a word of its letter sized to put the cut there, so the
 * three are told apart by that word, and holds every form. The open block reads as the base
 * grammar reads it, so the display formula's start shows as its text and the fence's as code,
 * display formulas the head holds whole stay formulas, and the opened inline formula shows as
 * its dollar and the character it keeps.
 */
export function excerptCutRecords(
  opener: string,
  shown: string,
  runes: number
): readonly CutRecord[] {
  const [display = "", equation = ""] = READING_MATH_SOURCES["display-formula"];
  const [fence = ""] = READING_MATH_SOURCES["math-fence"];
  const sized = (letter: string, before: (word: string) => string, kept: number) =>
    letter.repeat(runes - kept - [...before("")].length);
  const displayWord = sized(
    "d",
    (word) => `> ${opener} ${word}.\n>\n${quoted("$$")}\n> `,
    KEPT_OF_SOURCE
  );
  const fenceWord = sized(
    "f",
    (word) =>
      `> ${opener} ${word}.\n>\n${quoted(`${DISPLAY_FORMULA}\n\n${EQUATION_FORMULA}\n\n\`\`\`math`)}\n> `,
    KEPT_OF_SOURCE
  );
  const inlineWord = sized("i", (word) => `> ${opener} ${word} $`, 1);
  const kept = (source: string, count = KEPT_OF_SOURCE) => source.slice(0, count);
  return [
    {
      cut: {
        intact: [],
        ordinary: `${shown} ${displayWord}. $$ ${kept(display)}`,
        shows: `${shown} ${displayWord}. $$ ${kept(display)}`,
      },
      text: quoted(`${opener} ${displayWord}.\n\n${MATH_BLOCKS}\n\n${MATH_LINE}`),
    },
    {
      cut: {
        intact: ["display-formula"],
        ordinary: `${shown} ${fenceWord}. $$ ${display} $$ $$ ${equation} $$ ${kept(fence)}`,
        shows: `${shown} ${fenceWord}. ${kept(fence)}`,
      },
      text: quoted(`${opener} ${fenceWord}.\n\n${MATH_BLOCKS}\n\n${MATH_LINE}`),
    },
    {
      cut: {
        intact: [],
        ordinary: `${shown} ${inlineWord} $${kept(INLINE_SOURCE, 1)}`,
        shows: `${shown} ${inlineWord} $${kept(INLINE_SOURCE, 1)}`,
      },
      text: quoted(`${opener} ${inlineWord} $${INLINE_SOURCE}$ first.\n\n${MATH_BLOCKS}`),
    },
  ];
}

/**
 * A record whose head cut to `characters` characters of its drawn text, as `treeHead` cuts a
 * stored tree, falls inside its inline formula: the lead word and a word of `w` fill all but one
 * character before the formula, so the cut leaves room for one character of its source, and every
 * block form follows past the cut. A cut keeps a formula whole or drops it, so on a Dispatch that
 * creates math the head ends at the text before the formula and draws none of it; on one that
 * creates none the formula is text, and the head ends at that text's last space within the bound.
 */
export function inlineCutRecord(characters: number): CutRecord {
  const before = characters - 1;
  const word = "w".repeat(before - READING_LEAD.length - 2);
  return {
    cut: {
      intact: [],
      ordinary: `${READING_LEAD} ${word}…`,
      shows: `${READING_LEAD} ${word} …`,
    },
    text: `${READING_LEAD} ${word} $${INLINE_SOURCE}$ first.\n\n${MATH_BLOCKS}`,
  };
}

/**
 * How a surface's host shows a reference (R6): `link`, a record a reader reads, where each
 * reference is a link; `inert`, the inside of a link or a button, where each reference draws as
 * its name and links nothing; `written`, a diff, where the text is the characters as written.
 */
export type ReadingShape = "link" | "inert" | "written";

/**
 * Holds `scope` to what R6 and R8 say a surface of `shape` shows for `readingText(world,
 * forms)`. `link` and `inert`: each form reads as its node's current reading - an issue as its
 * status mark and its key, named by its key, its status's words and its title, the question a `#id`
 * names, the comment a short id names, and `@` and the session's current title rather than the name
 * the text wrote for it - but a worded link, which reads as its issue's status mark and the words
 * its author wrote; and none is left as the characters written: no `dispatch://`, no origin of this
 * dashboard, no `#id`, no id prefix. `link` makes each a link that opens its node, `inert` none.
 * Each math form the surface carries draws as R3 says (`expectReadsMath`). `written`: the text as
 * stored.
 */
export async function expectReadsReferences(
  scope: Locator,
  world: ReadingWorld,
  shape: ReadingShape,
  forms: readonly DispatchReadingForm[] = world.forms
): Promise<void> {
  if (shape === "written") {
    const text = readingText(world, forms);
    await expect(scope).toContainText(text);
    expect(await scope.textContent(), "the text shows byte for byte as written").toContain(text);
    await expect(
      scope.locator("[data-math]"),
      "no formula is drawn from the characters"
    ).toHaveCount(0);
    return;
  }
  await expectReadsForms(scope, formReadings(world, forms), shape);
  await expectReadsMath(scope, world);
}

/** Whether the Dispatch the walk runs against creates math: the server and the dashboard were
 *  started and built with `DISPATCH_TEST_CREATE_STAGED=1`, as every math row of the e2e suite
 *  reads it. Every reading spec takes it from here, so the walk's negative control, which holds
 *  it true on an ordinary Dispatch, reaches each of them. */
export const CREATES_MATH = process.env.DISPATCH_TEST_CREATE_STAGED === "1";

/** A formula that reports an error: its shell settled in error, or an error element holding the
 *  error's text. The documents' editor keeps an empty error element in every formula it draws
 *  (`proof-editor/src/math-view.ts`), so an empty one is no error. */
export const FORMULA_ERROR = '[data-math-state="error"], [data-math-error]:not(:empty)';

/** One formula `scope` holds: the source its shell carries, whether it settled and how, and
 *  whether KaTeX drew it. */
interface DrawnFormula {
  readonly source: string;
  readonly state: string | undefined;
  readonly katex: boolean;
}

/**
 * Holds `scope` to what R3 says a surface shows of the text's math. On a Dispatch that creates
 * math, each formula of each math form `world` carries is one formula drawn by KaTeX and settled
 * with no error, found by its source, and no other formula is drawn; a block form the surface
 * cannot carry, as one that shows one line of its record, leaves nothing: no formula, no error, no
 * `$$`, no fence and none of its source. On a Dispatch that creates none - the walk's own negative
 * control - no formula is drawn, and the inline formula shows as the dollars and source the text
 * wrote.
 */
export async function expectReadsMath(
  scope: Locator,
  world: Pick<ReadingWorld, "math">
): Promise<void> {
  const inline = `$${INLINE_SOURCE}$`;
  if (!CREATES_MATH) {
    await expect(
      scope.locator("[data-math]"),
      "a Dispatch that creates no math draws no formula"
    ).toHaveCount(0);
    await expect(scope, "the inline formula shows as the text wrote it").toContainText(inline);
    return;
  }
  const expected = drawnSources(world.math);
  await expect
    .poll(() => drawnFormulas(scope), {
      message: "each math form the surface carries draws as one KaTeX formula, and no other",
    })
    .toEqual(expected);
  await expect(scope.locator(FORMULA_ERROR), "no formula reports an error").toHaveCount(0);
  await expect(scope, "the inline formula is no longer the dollars written").not.toContainText(
    inline
  );
  for (const form of DISPATCH_READING_MATH_FORMS.filter((one) => !world.math.includes(one))) {
    for (const source of READING_MATH_SOURCES[form]) {
      await expect(
        scope,
        `nothing of the ${form} the surface cannot carry shows`
      ).not.toContainText(source);
    }
  }
  if (!world.math.includes("display-formula")) {
    await expect(scope, "no `$$` of a display formula is left").not.toContainText("$$");
  }
  if (!world.math.includes("math-fence")) {
    await expect(scope, "no fence of a math block is left").not.toContainText("```");
  }
}

/**
 * Holds a decision card's heading to what `decision-heading-words` draws where the decision's
 * question is `readingLine`: one link whose words are the question's plain-text projection; each
 * form `world` carries read as its node's name and none left as written, but for the party and
 * the worded link on a Dispatch that creates no math, which read as their words; the inline
 * formula's source among the words, without its dollars on a Dispatch that creates math and with
 * them on one that creates none, as `expectReadsMath` holds it; and no formula drawn there. A
 * block ask's question holds paragraphs alone (its content rule, `paragraph+ bullet_list?`), and
 * the server refuses one that holds a display formula or a fenced math block
 * (`INVALID_ASK_BLOCK`), so the question is the line of forms and holds neither block form.
 */
export async function expectReadsHeadingWords(card: Locator, world: ReadingWorld): Promise<void> {
  const link = card.getByRole("heading", { level: 3 }).getByRole("link");
  await expect(link, "the decision's heading is one link").toHaveCount(1);
  // The link holds the question as written until the projection has answered and named its
  // references, and the formula's source is among those characters too.
  await expect(link, "no reference is left as its address").not.toContainText("dispatch://");
  await expect(link, "the heading's words hold the inline formula's source").toContainText(
    INLINE_SOURCE
  );
  const inline = `$${INLINE_SOURCE}$`;
  if (CREATES_MATH) {
    await expect(link, "the inline formula is no longer the dollars written").not.toContainText(
      inline
    );
  } else {
    await expect(link, "the inline formula shows as the text wrote it").toContainText(inline);
  }
  await expect(link.locator("[data-math], .katex"), "the heading draws no formula").toHaveCount(0);
  for (const source of [
    ...READING_MATH_SOURCES["display-formula"],
    ...READING_MATH_SOURCES["math-fence"],
  ]) {
    await expect(link, "the heading holds no block form").not.toContainText(source);
  }
  // On a document that reads no math, a block ask's question is drawn from its flat text
  // (`resolveAskQuestions` in `api/block_asks.go`), which keeps a link's words and drops its
  // address (`pmdoc.FlatText`), so the party and the worded link read as the words written.
  const written: Partial<Record<DispatchReadingForm, string>> = CREATES_MATH
    ? {}
    : { party: `@${READING_SESSION_PICKED_NAME}`, "worded-link": WORDED_LINK_WORDS };
  for (const { form, reads, unread } of formReadings(world)) {
    const words = written[form];
    if (words !== undefined) {
      await expect(link, `the ${form} reads as the words written`).toContainText(words);
      continue;
    }
    await expect(link, `the ${form} reads as its node's name`).toContainText(reads);
    if (unread !== undefined) {
      await expect(link, `the ${form} is not left as written`).not.toContainText(unread);
    }
  }
}

/** The formulas `forms` draw, each ready and drawn by KaTeX, in the order of their sources. */
function drawnSources(
  forms: readonly DispatchReadingMathForm[],
  sources: Readonly<Partial<Record<DispatchReadingMathForm, readonly string[]>>> = {}
): DrawnFormula[] {
  return forms
    .flatMap((form) => sources[form] ?? READING_MATH_SOURCES[form])
    .map((source) => ({ katex: true, source, state: "ready" }))
    .sort((one, other) => one.source.localeCompare(other.source));
}

/** Each formula `scope` holds, in the order of their sources. */
async function drawnFormulas(scope: Locator): Promise<DrawnFormula[]> {
  const drawn = await scope.locator("[data-math]").evaluateAll((shells) =>
    shells.map((shell) => ({
      katex: shell.querySelector(".katex") !== null,
      source: shell.querySelector("[data-math-source]")?.textContent ?? "",
      state: (shell as HTMLElement).dataset.mathState,
    }))
  );
  return drawn.sort((one, other) => one.source.localeCompare(other.source));
}

/** What a host shows of a record whose cut starts or ends inside a block form: the math forms the
 *  cut keeps whole, and the text the host shows outside them, whitespace collapsed, on a Dispatch
 *  that creates math (`shows`) and on one that creates none (`ordinary`). */
export interface CutReading {
  readonly intact: readonly DispatchReadingMathForm[];
  readonly sources?: Readonly<Partial<Record<DispatchReadingMathForm, readonly string[]>>>;
  readonly shows: string;
  readonly ordinary: string;
}

/**
 * Holds `scope`, one host showing such a cut, to what the architect's conditions for a cut say.
 * On a Dispatch that creates math, each form `cut` keeps whole is one formula drawn by KaTeX and
 * ready, found by its source, and no other formula is drawn - none empty, none from part of a
 * source. On a Dispatch that creates none, no formula is drawn. On both, no formula reports an
 * error and the text outside the formulas is the one `cut` names. What the host shows is
 * attached to the row's result, so the evidence names it.
 */
export async function expectCutReads(scope: Locator, what: string, cut: CutReading): Promise<void> {
  await expect(scope).toHaveCount(1);
  if (!CREATES_MATH) {
    await expect(scope.locator("[data-math]"), `${what}: no formula is drawn`).toHaveCount(0);
  } else {
    const expected = drawnSources(cut.intact, cut.sources);
    await expect
      .poll(() => drawnFormulas(scope), {
        message: `${what}: each form the cut keeps whole draws as one KaTeX formula, and no other`,
      })
      .toEqual(expected);
  }
  await expect(scope.locator(FORMULA_ERROR), `${what}: no formula reports an error`).toHaveCount(0);
  // A status glyph is a picture with a title of its own, not text the record holds.
  const outside = await scope.evaluate((element) => {
    const copy = element.cloneNode(true) as HTMLElement;
    for (const drawn of copy.querySelectorAll("[data-math], svg")) drawn.remove();
    return (copy.textContent ?? "").replace(/\s+/gu, " ").trim();
  });
  expect(outside, `${what}: the text the host shows outside its formulas`).toBe(
    CREATES_MATH ? cut.shows : cut.ordinary
  );
  await test.info().attach(`${what}: what the host shows`, {
    body: await scope.innerText(),
    contentType: "text/plain",
  });
}

/** Holds `scope` to each of `readings`, for a host of `shape`: the check `expectReadsReferences`
 *  makes of `readingText`, for a driver that stores the forms in a text of its own shape. */
export async function expectReadsForms(
  scope: Locator,
  readings: readonly FormReading[],
  shape: "link" | "inert"
): Promise<void> {
  for (const { form, label, opens, reads, reference, status, unread } of readings) {
    const drawn = scope.locator(`[data-dispatch-ref="${reference}"]`).first();
    await expect(drawn, `the ${form} reads as its node's name`).toHaveText(reads);
    const mark = drawn.locator("svg[data-status-glyph]");
    if (status === undefined) {
      await expect(mark, `the ${form} draws no status mark`).toHaveCount(0);
    } else {
      await expectStatusMark(mark, status, `the ${form}`);
    }
    if (label === undefined) {
      await expect(drawn, `the ${form} is named by what it draws`).not.toHaveAttribute(
        "aria-label"
      );
    } else {
      await expect(drawn, `the ${form} is named by its key, status and title`).toHaveAttribute(
        "aria-label",
        label
      );
    }
    if (shape === "link") {
      await expect(drawn, `the ${form} opens its node`).toHaveAttribute("href", opens);
    }
    if (unread !== undefined) {
      await expect(scope, `the ${form} is not left as written`).not.toContainText(unread);
    }
  }
  await expect(scope).not.toContainText("dispatch://");
  if (shape === "inert") {
    await expect(scope.locator("a[href][data-dispatch-ref]")).toHaveCount(0);
  }
}
