import {
  DISPATCH_WRITING_BOXES,
  type DispatchWriting,
  type DispatchWritingBox,
  type DispatchWritingBoxReach,
  dispatchWritingBox,
} from "@legion/contracts";
import { expect, type Locator } from "@playwright/test";

import type { MessageDeliveryMode } from "../web/src/api/types";
import { BOX_PICKER_LINES, CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { REF_PICKER_WORDS } from "../web/src/features/refs/ref-picker";
import { type FakeSession, getBusEvents, getSentMessages, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getComment,
  listSessionAnswers,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { editorDocument } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { expectNoneOf } from "./none-of";
import {
  expectPickerArrowWalk,
  highlightedRow,
  openRefPicker,
  pickerRows,
  refPicker,
} from "./ref-picker";
import { sessionIds } from "./session-ids";

export const QUERY = "zephyr";

export const NO_MATCH = "zzqqxx";

export const SCROLL_QUERY = "@release coordinator";
export const SCROLL_ROWS = 30;

export const OFF_ISSUE_PERSON = "bob";

export const ANCHOR = "The anchor paragraph sits here.";

const HOST_TITLE = "Where a person writes";

export const SESSION: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/srv/zephyr",
  machine_id: "box-zephyr",
  roles: [],
  session_id: sessionIds.planner,
  title: "Zephyr bot",
};

export const SESSION_MENTION = `[@${SESSION.title}](dispatch://agent/${SESSION.session_id})`;

const AGENT = { actor: { id: SESSION.session_id, kind: "session" as const }, as: "agent" as const };

const ISSUE_PERSON = "dana@example.test";

export interface BoxWorld {
  readonly host: string;
  readonly spec: string;
  readonly target: string;
  readonly comment: string;
  readonly message: string;
  readonly targeted: string;
  readonly anchored: string;
  readonly ask: string;
}

export type BoxWorldOptions = {
  readonly askedBy?: string;
  readonly extraSessions?: readonly FakeSession[];
};

export async function seedWritingBoxes(options: BoxWorldOptions = {}): Promise<BoxWorld> {
  await createProject({ key: "CORE", name: "Core" });
  const host = await createIssue({
    project: "CORE",
    spec: `${ANCHOR}\n`,
    title: HOST_TITLE,
  });
  const target = await createIssue({ project: "CORE", title: "Zephyr rollout" });
  const document = await createIssueArtifact(
    target.key,
    { content: "# Zephyr\n\nThe zephyr plan.\n", name: "zephyr.md" },
    AGENT
  );
  expect(document.artifact.slug).toBe("zephyr-md");
  await setLiveSessions([
    SESSION,
    ...Array.from({ length: SCROLL_ROWS }, (_, index) => ({
      session_id: `release-coordinator-${index}`,
      title: `Release coordinator ${String(index).padStart(2, "0")}`,
    })),
    ...(options.extraSessions ?? []),
  ]);
  await createComment(host.key, { body: "Looking at it." }, AGENT);
  await createComment(host.key, { body: "A person writes here." }, { login: ISSUE_PERSON });
  const comment = await createComment(host.key, { body: "A thread to answer." });
  await createComment(host.key, { body: "The session answers.", reply_to: comment.id }, AGENT);
  const message = await createMessage(host.key, { body: "A message to answer." });
  await createMessage(
    host.key,
    { body: "The session answers it.", in_reply_to: message.id },
    AGENT
  );
  const targeted = await createMessage(host.key, {
    body: "Can this ship?",
    delivery: "btw",
    target: `session:${SESSION.session_id}`,
  });
  const anchored = await createComment(host.key, {
    anchor: { artifact: "spec", quote: ANCHOR },
    body: "A margin thread to answer.",
  });
  expect(anchored.anchor?.quote).toBe(ANCHOR);
  const ask = await createAsk(
    host.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way does it go?" },
    options.askedBy === undefined
      ? AGENT
      : { actor: { id: options.askedBy, kind: "session" }, as: "agent" }
  );
  return {
    anchored: anchored.id,
    ask: ask.id,
    comment: comment.id,
    host: host.key,
    message: message.id,
    spec: host.primary_artifact_id,
    target: target.key,
    targeted: targeted.id,
  };
}

export async function seedArchitecture(): Promise<void> {
  const repo = "legion/writing-boxes-arch";
  await seedFakeGithub({
    [repo]: {
      contents: "read",
      files: { "web.md": "---\ntitle: Web\n---\nThe **SPA**.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo });
  const source = await syncArchitectureSource("CORE", repo);
  expect(source.last_error).toBeNull();
}

export const DOOR_ROWS: Record<"[[" | "@" | "#", readonly string[]> = {
  "[[": ["Artifacts: zephyr.md", "Issues: Zephyr rollout", `Agents: ${SESSION.title}`],
  "@": [`Agents: ${SESSION.title}`],
  "#": ["Issues: Zephyr rollout"],
};

export const AUTOSAVED_DOOR_ROWS: Record<"[[" | "@" | "#", readonly string[]> = {
  "[[": [`Issues: ${HOST_TITLE}`, "Artifacts: spec.md"],
  "@": [],
  "#": [`Issues: ${HOST_TITLE}`],
};

export function rowsOfBox(box: DispatchWritingBox): DispatchWritingBoxReach[] {
  return DISPATCH_WRITING_BOXES.filter((row) => row.box === box && row.covered);
}

export function coveredBoxes(): DispatchWritingBox[] {
  return [...new Set(DISPATCH_WRITING_BOXES.filter((row) => row.covered).map((row) => row.box))];
}

const BUS_WRITES: readonly DispatchWriting[] = ["ask-answer"];

export const BUS_BOXES: readonly DispatchWritingBox[] = coveredBoxes().filter((box) =>
  rowsOfBox(box).some((row) => BUS_WRITES.includes(row.write))
);

interface OwnWords {
  readonly empty: string;
  readonly targets: string;
}

const OWN_WORDS: Partial<Record<DispatchWritingBox, OwnWords>> = {
  "issue-page-composer": {
    empty: BOX_PICKER_LINES.empty,
    targets: CONTROL_LABELS.composer_mentioned,
  },
};

async function ownWordsOf(field: Locator): Promise<OwnWords | undefined> {
  for (const [box, own] of Object.entries(OWN_WORDS)) {
    const reach = rowsOfBox(box as DispatchWritingBox)[0]?.reach;
    if (own === undefined || reach === undefined) continue;
    if (await field.evaluate((node, selector) => node.closest(selector) !== null, reach)) {
      return own;
    }
  }
  return undefined;
}

async function expectDoors(field: Locator): Promise<void> {
  await keyboardOnly(field);
  await openRefPicker(field, SCROLL_QUERY);
  await expectPickerArrowWalk(field, SCROLL_ROWS);
  for (const door of ["[[", "@", "#"] as const) {
    await field.fill("");
    const list = await openRefPicker(field, `${door}${QUERY}`);
    await expect
      .poll(() => pickerRows(list), { message: `the ${door} door's rows` })
      .toEqual(DOOR_ROWS[door]);
  }
  await field.fill("");
  const empty = await openRefPicker(field, `[[${NO_MATCH}`);
  const own = await ownWordsOf(field);
  if (own !== undefined) {
    await expect(empty.getByTestId("ref-picker-empty")).toHaveText(own.empty);
    await field.fill("");
    return;
  }
  await expect(empty.getByTestId("ref-picker-empty")).toHaveText(REF_PICKER_WORDS.empty);
  await field.fill("");
}

export async function expectOffIssuePerson(field: Locator): Promise<void> {
  const list = await openRefPicker(field, `@${OFF_ISSUE_PERSON}`);
  await expect(
    list.locator('[data-ref-kind="person"]').filter({ hasText: OFF_ISSUE_PERSON })
  ).toBeVisible();
  await field.fill("");
}

export async function keyboardOnly(field: Locator): Promise<void> {
  await field.page().mouse.move(0, 0);
}

const DATE_MENTION = "@date";
export const CALENDAR_DAY = "2026-03-08";
export const CALENDAR_DAY_LINK = `[${CALENDAR_DAY}](dispatch-time:${CALENDAR_DAY})`;

export function withoutAuthorship(markdown: string): string {
  return markdown.replace(/<span data-proof="authored" data-by="[^"]+">([^<>]*)<\/span>/gu, "$1");
}

export async function openDateMention(field: Locator): Promise<Locator> {
  await expect(field).toBeVisible();
  await keyboardOnly(field);
  await field.pressSequentially(DATE_MENTION);
  const beforeCaret = await field.evaluate((node) =>
    node instanceof HTMLTextAreaElement ? node.value.slice(0, node.selectionStart) : null
  );
  if (beforeCaret !== null) expect(beforeCaret.endsWith(DATE_MENTION)).toBe(true);
  const option = refPicker(field.page()).getByRole("option", { exact: true, name: "Date" });
  await expect(option, "the mention offers a calendar date").toBeVisible();
  return option;
}

export function dateDialog(field: Locator): Locator {
  return field.page().getByRole("dialog", { exact: true, name: "Pick a date" });
}

export async function insertCalendarDate(
  field: Locator,
  withInput: "keyboard" | "pointer",
  time?: string
): Promise<void> {
  const option = await openDateMention(field);
  if (withInput === "keyboard") await field.press("Enter");
  else await option.click();

  const dialog = dateDialog(field);
  const date = dialog.getByLabel("Date", { exact: true });
  if (withInput === "pointer") await date.click();
  await date.fill(CALENDAR_DAY);
  if (time !== undefined) await dialog.getByLabel("Time", { exact: true }).fill(time);
  const insert = dialog.getByRole("button", { exact: true, name: "Insert date" });
  if (withInput === "keyboard") await insert.press("Enter");
  else await insert.click();
  await expect(dialog).toBeHidden();
  await expect(field).toBeFocused();
}

export async function expectDateMention(field: Locator): Promise<void> {
  const currentText = (node: Element) =>
    node instanceof HTMLTextAreaElement ? node.value : node.textContent;
  const caretOffset = (node: Element) => {
    if (node instanceof HTMLTextAreaElement) return node.selectionStart;
    const selection = node.ownerDocument.getSelection();
    if (!selection?.focusNode || !node.contains(selection.focusNode)) return null;
    const before = node.ownerDocument.createRange();
    before.selectNodeContents(node);
    before.setEnd(selection.focusNode, selection.focusOffset);
    return before.toString().length;
  };
  const clearDate = async (initial: string) => {
    if (await field.evaluate((node) => node instanceof HTMLTextAreaElement)) {
      await field.fill(initial);
    } else {
      await field.press("Shift+Home");
      await field.press("Backspace");
    }
    await expect.poll(() => field.evaluate(currentText)).toBe(initial);
  };
  const initial = (await field.evaluate(currentText)) ?? "";
  const option = await openDateMention(field);
  const before = await field.evaluate(currentText);
  const caret = await field.evaluate(caretOffset);
  expect(caret).not.toBeNull();
  expect(before).toContain(DATE_MENTION);
  await expect(option).toHaveAttribute("aria-selected", "true");
  await field.press("Enter");
  const dialog = dateDialog(field);
  const date = dialog.getByLabel("Date", { exact: true });
  await expect(date).toBeFocused();
  await date.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(refPicker(field.page())).toBeHidden();
  await expect(field).toBeFocused();
  await expect.poll(() => field.evaluate(currentText)).toBe(before);
  await expect.poll(() => field.evaluate(caretOffset)).toBe(caret);
  await clearDate(initial);

  await insertCalendarDate(field, "keyboard");
  if (await field.evaluate((element) => element instanceof HTMLTextAreaElement)) {
    await expect.poll(async () => (await field.inputValue()).trimEnd()).toBe(CALENDAR_DAY_LINK);
  } else {
    await expect(field.getByText(CALENDAR_DAY, { exact: true })).toBeVisible();
    const { markdown } = await editorDocument(field);
    expect(withoutAuthorship(markdown)).toContain(CALENDAR_DAY_LINK);
  }
  await clearDate(initial);
}

async function expectCaretPick(field: Locator, world: BoxWorld): Promise<void> {
  await keyboardOnly(field);
  await field.fill(" then deploy");
  await field.press("Home");
  await field.pressSequentially(`Ship after #${QUERY}`);
  const list = refPicker(field.page());
  await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]);
  await expect(highlightedRow(list)).toContainText(world.target);
  await field.press("Enter");
  await expect(field).toHaveValue(`Ship after dispatch://${world.target} then deploy`);
  await field.fill("");
}

const DELIVERED_WORDS = " can you take a look?";

export type SendBox = () => Promise<void>;

export interface CommentRecipients {
  readonly sessionIds: readonly string[];
  readonly mode: MessageDeliveryMode;
}

const PLAIN_MODE = "steer";

async function framesSince(
  before: number
): Promise<{ message: unknown; mode: unknown; target_session: unknown }[]> {
  return (await getSentMessages()).slice(before).map((sent) => {
    const payload = typeof sent.payload === "string" ? JSON.parse(sent.payload) : undefined;
    return {
      message: sent.message,
      mode: payload?.delivery?.mode,
      target_session: sent.target_session,
    };
  });
}

const held = new Set<string>();

export function startHolding(): void {
  held.clear();
}

export function heldRows(): string[] {
  return [...held].sort();
}

export function heldRow(box: DispatchWritingBox, write: DispatchWriting): void {
  if (dispatchWritingBox(box, write).delivers) {
    throw new Error(`${box} writing ${write} delivers, so only the frame its send makes holds it`);
  }
  held.add(`${box}/${write}`);
}

function commentOfFrame(sent: Record<string, unknown> | undefined): string {
  const payload = typeof sent?.payload === "string" ? JSON.parse(sent.payload) : undefined;
  const id = payload?.delivery?.comment_id;
  if (typeof id !== "string") throw new Error(`a frame names no comment: ${JSON.stringify(sent)}`);
  return id;
}

export async function expectSend(
  box: DispatchWritingBox,
  write: DispatchWriting,
  body: string,
  send: SendBox,
  recipients?: CommentRecipients
): Promise<void> {
  const one = [{ message: body, mode: PLAIN_MODE, target_session: SESSION.session_id }];
  const message = `${box} writing ${write}: the frames its send made`;
  const before = (await getSentMessages()).length;
  await send();
  if (recipients !== undefined) {
    const sessions = [...new Set([SESSION.session_id, ...recipients.sessionIds])];
    const bySession = (a: { target_session: unknown }, b: { target_session: unknown }) =>
      String(a.target_session).localeCompare(String(b.target_session));
    await expect
      .poll(async () => (await getSentMessages()).length, { message })
      .toBeGreaterThan(before);
    const comment = commentOfFrame((await getSentMessages())[before]);
    const stored = (await getComment(comment)).comment;
    expect(stored.body).toContain(body);
    const expected = sessions
      .map((session) => ({
        message: stored.body,
        mode: recipients.mode,
        target_session: session,
      }))
      .sort(bySession);
    await expect
      .poll(async () => (await framesSince(before)).sort(bySession), { message })
      .toEqual(expected);
    await expect
      .poll(
        async () =>
          ((await getComment(comment)).comment.deliveries ?? [])
            .map((sent) => ({ state: sent.state, target_session: sent.session_id }))
            .sort(bySession),
        { message: `${box} writing ${write}: how comment ${comment}'s deliveries settled` }
      )
      .toEqual(
        sessions.map((session) => ({ state: "sent", target_session: session })).sort(bySession)
      );
    expect(
      (await framesSince(before)).sort(bySession),
      `${message}, read again once its deliveries settled`
    ).toEqual(expected);
    held.add(`${box}/${write}`);
    return;
  }
  await expect.poll(() => framesSince(before), { message }).toEqual(one);
  const comment = commentOfFrame((await getSentMessages())[before]);
  const settled = async () =>
    ((await getComment(comment)).comment.deliveries ?? []).map((sent) => sent.state);
  await expect
    .poll(settled, {
      message: `${box} writing ${write}: how comment ${comment}'s delivery settled`,
    })
    .toEqual(["sent"]);
  expect(await framesSince(before), `${message}, read again once its delivery settled`).toEqual(
    one
  );
  held.add(`${box}/${write}`);
}

async function answerCopies(
  body: string,
  session?: string
): Promise<{ namedTargets: unknown; sameEvent: boolean; session: string }[]> {
  return (await getBusEvents(session))
    .filter(
      (event) =>
        event.type === "ask.answered" &&
        (event.payload?.answer as { text?: unknown } | null | undefined)?.text === body
    )
    .map((event) => ({
      namedTargets: event.payload?.named_targets ?? [],
      sameEvent: event.envelopeEventId === `dispatch-${String(event.id)}`,
      session: event.session,
    }));
}

async function answerRecordedFor(session: string, body: string): Promise<boolean> {
  return ((await listSessionAnswers(session)).items ?? []).some(
    (item) => item.kind === "answer" && item.text === body
  );
}

async function expectBusSend(
  box: DispatchWritingBox,
  write: DispatchWriting,
  body: string,
  send: SendBox,
  delivers: boolean
): Promise<void> {
  const message = `${box} writing ${write}: the copies of its answer the bus carried`;
  await send();
  if (delivers) {
    const one = [
      {
        namedTargets: [`session:${SESSION.session_id}`],
        sameEvent: true,
        session: SESSION.session_id,
      },
    ];
    await expect.poll(() => answerCopies(body, SESSION.session_id), { message }).toEqual(one);
    await expect
      .poll(() => answerRecordedFor(SESSION.session_id, body), {
        message: `${box} writing ${write}: the outbox's record of the copy ${SESSION.session_id} got`,
      })
      .toBe(true);
    expect(
      await answerCopies(body, SESSION.session_id),
      `${message} to ${SESSION.session_id}, read again once the outbox recorded it`
    ).toEqual(one);
  } else {
    await expect
      .poll(async () => (await answerCopies(body)).length, { message })
      .toBeGreaterThan(0);
    const [first] = await answerCopies(body);
    const reached = first?.session ?? "";
    await expect
      .poll(() => answerRecordedFor(reached, body), {
        message: `${box} writing ${write}: the outbox's record of the copy ${reached} got`,
      })
      .toBe(true);
    expectNoneOf(await answerCopies(body), {
      amongAtLeast: 1,
      are: (copy) => copy.session === SESSION.session_id,
      matched: `copies for ${SESSION.session_id}, the session picked in a box whose list says it tells nobody`,
      measured: `copies of the answer ${box} writing ${write} sent`,
    });
  }
  held.add(`${box}/${write}`);
}

export async function expectDeliveryClaim(
  field: Locator,
  box: DispatchWritingBox,
  write: DispatchWriting,
  send?: SendBox,
  recipients?: CommentRecipients
): Promise<void> {
  const delivers = dispatchWritingBox(box, write).delivers;
  const sends = delivers ? send : null;
  if (sends === undefined) {
    throw new Error(`${box} writing ${write} delivers, and its driver passes no send to prove it`);
  }
  const bus = BUS_WRITES.includes(write);
  if (bus && send === undefined) {
    throw new Error(
      `${box} writing ${write} goes by the bus, and its driver passes no send to hold it there`
    );
  }
  const typeDeliveredWords = async (): Promise<string> => {
    await field.press("End");
    await field.pressSequentially(DELIVERED_WORDS);
    const body = `${SESSION_MENTION}${DELIVERED_WORDS}`;
    await expect(field).toHaveValue(body);
    if (bus || box === "conversation-composer") {
      await field.press("Control+Home");
      await field.pressSequentially("Due  ");
      await field.press("ArrowLeft");
      await insertCalendarDate(field, "pointer");
      const dated = `Due ${CALENDAR_DAY_LINK} ${body}`;
      await expect(field).toHaveValue(dated);
      return dated;
    }
    return body;
  };
  const sendAndHold = (body: string, sender: SendBox): Promise<void> =>
    bus
      ? expectBusSend(box, write, body, sender, delivers)
      : expectSend(box, write, body, sender, recipients);
  const page = field.page();
  await keyboardOnly(field);
  await field.fill("");
  await field.pressSequentially(`@${QUERY}`);
  const list = refPicker(page);
  await expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]);
  await field.press("Enter");
  const own = OWN_WORDS[box];
  if (own !== undefined) {
    const named = page.getByRole("list", { name: own.targets });
    if (sends === null) {
      await expect(named).toHaveCount(0);
      if (bus && send !== undefined) {
        await sendAndHold(await typeDeliveredWords(), send);
        return;
      }
      await field.fill("");
      held.add(`${box}/${write}`);
      return;
    }
    await expect(named).toHaveText(SESSION.title);
    await sendAndHold(await typeDeliveredWords(), sends);
    return;
  }
  const targets = page.getByRole("list", { name: "Mention targets" });
  if (sends === null) {
    await expect(targets).toHaveCount(0);
    if (bus && send !== undefined) {
      await sendAndHold(await typeDeliveredWords(), send);
      return;
    }
    await field.fill("");
    held.add(`${box}/${write}`);
    return;
  }
  await expect(targets).toHaveText(`session:${SESSION.session_id}`);
  await sendAndHold(await typeDeliveredWords(), sends);
}

export async function walkBox(field: Locator, world: BoxWorld): Promise<void> {
  await field.fill("");
  await expectDateMention(field);
  await expectDoors(field);
  await expectCaretPick(field, world);
}
