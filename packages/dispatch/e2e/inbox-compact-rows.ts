import { inboxThreadRow } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createArtifactAsk,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
  dismissInbox,
  getInbox,
  listMyReplies,
  patchIssue,
  requestApproval,
  setGatedSteps,
  withOpenedAsk,
} from "./api";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { expect, type Page } from "./test";

export const LONG_DOCUMENT_NAME =
  "Incident response runbook for the eastern mirror nightly replay window";

const STATUSES = [
  ["in_progress", "In progress"],
  ["todo", "Todo"],
  ["backlog", "Backlog"],
  ["triage", "Triage"],
] as const;
const URGENCIES: Readonly<Record<string, string | undefined>> = {
  blocking: "Blocking",
  high: "High",
  med: "Medium",
  low: "Low",
};
const long = (start: string) =>
  `${start}: the mirror replays the ledger twice before it is trusted, the clocks drift by a few seconds an hour, and the audit reads both before it signs the window off.`;

export interface CompactRow {
  readonly id: string;
  readonly kind: "question" | "document" | "decision" | "approval" | "reply" | "agent";
  readonly author?: string;
  readonly key?: string;
  readonly status?: string;
  readonly priority?: string;
  readonly urgency?: string;
  readonly approval?: string;
  readonly title?: string;
  readonly text: string;
}

/** Read expectations come from the writes, not the new Inbox and replies fields. */
export async function seedCompactRows(mode: "short" | "long" | "picture" | "baseline") {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const rows: CompactRow[] = [];
  const baseline = mode === "baseline";
  const picture = mode === "picture";
  const matrix = !baseline && !picture;
  const cited = matrix
    ? await createIssue({ project: "CORE", title: "Replication runbook" })
    : null;
  if (matrix) {
    await createProject({ key: "GATE", name: "Gated" });
    await setGatedSteps("GATE", ["spec", "criteria"]);
  }

  async function issueFor(
    index: number,
    subject: string,
    project = "CORE",
    spec = "# Draft\n\nStill in review.\n"
  ) {
    const entry = STATUSES[index % STATUSES.length];
    if (entry === undefined) throw new Error(`no issue status for seed ${index}`);
    const [status, words] = entry;
    const priority = index % 5;
    const title = long(subject);
    const issue = await createIssue({ force: true, project, spec, title });
    await patchIssue(issue.key, {
      ...(status === "triage" ? {} : { status }),
      ...(priority === 4 ? {} : { priority }),
    });
    return {
      issue,
      props: {
        key: issue.key,
        priority: priority === 4 ? undefined : `P${priority}`,
        status: words,
        title,
      },
    };
  }

  for (const [index, urgency] of (
    ["blocking", "high", "med", "low", "med", "high"] as const
  ).entries()) {
    const { issue, props } = await issueFor(index, `Review sequence ${index + 1}`);
    const question = long(`Which service moves first in sequence ${index + 1}`);
    const ask = await createAsk(
      issue.key,
      {
        question: index === 0 && cited ? `dispatch://${cited.key} first. ${question}` : question,
        urgency,
      },
      asSession()
    );
    rows.push({
      ...props,
      approval: "Not requested",
      id: ask.id,
      kind: "question",
      text: question,
      urgency: URGENCIES[urgency],
    });
    if (baseline) break;
  }

  if (!picture) {
    const name = mode === "long" ? LONG_DOCUMENT_NAME : "Runbook";
    const { artifact } = await createProjectDocument("CORE", {
      content: "# Runbook\n\nRestart, reseed, reopen.\n",
      name,
    });
    const question = long("Does the runbook keep the old restart order");
    const ask = await createArtifactAsk(artifact.id, { question, urgency: "low" }, asSession());
    rows.push({ id: ask.id, key: name, kind: "document", text: question, urgency: "Low" });
  }

  const decisions = new Map<string, Omit<CompactRow, "id">>();
  for (const [index, urgency] of (["med", "blocking", "low"] as const).entries()) {
    const id = `choose-sequence-${index + 1}`;
    const text = long(`Which host moves first for change ${index + 1}`);
    const spec = `# Decision\n\n:::ask{#${id} urgency="${urgency}" multiple="false" state="open"}\n${text}\n\n- Ledger first\n- Mirror first\n:::\n`;
    const { props } = await issueFor(index, `Replay cutoff ${index + 1}`, "CORE", spec);
    decisions.set(id, {
      ...props,
      approval: "Not requested",
      kind: "decision",
      text,
      urgency: URGENCIES[urgency],
    });
    if (baseline) break;
  }

  for (let index = 0; index < (baseline ? 1 : 3); index++) {
    const gated = matrix && index === 2;
    const { issue, props } = await issueFor(
      index + 1,
      `Runbook draft ${index + 1}`,
      gated ? "GATE" : "CORE"
    );
    const summary = long(`Review runbook draft ${index + 1}`);
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary }, asSession())
    );
    const approval = gated ? "Spec · Awaiting approval" : "Awaiting approval";
    rows.push({
      ...props,
      approval,
      id: ask.id,
      kind: "approval",
      text: ask.question,
      urgency: URGENCIES[ask.urgency ?? ""],
    });
    if (gated) {
      const text = long("May replay start before sign-off");
      const question = await createAsk(issue.key, { question: text, urgency: "high" }, asSession());
      rows.push({ ...props, approval, id: question.id, kind: "question", text, urgency: "High" });
    }
  }
  if (matrix) {
    const { issue, props } = await issueFor(2, "Audit step for rotation", "GATE");
    const text = long("Should the audit wait for the spec");
    const ask = await createAsk(issue.key, { question: text, urgency: "med" }, asSession());
    rows.push({
      ...props,
      approval: "Spec · Not requested",
      id: ask.id,
      kind: "question",
      text,
      urgency: "Medium",
    });
  }

  let done: string | undefined;
  for (let index = 0; index < (baseline ? 1 : 4); index++) {
    const { issue, props } = await issueFor(index + 1, `Quarterly audit ${index + 1}`);
    const title = long(`Please review the clock test ${index + 1}`);
    const text = long(`The clock test ${index + 1} passed`);
    const thread = await seedCommentThread(
      issue.key,
      title,
      `${text}\n\nThis second line must not be shown.`
    );
    const id = replyRowId(thread);
    if (matrix && index === 3) {
      const { rows: waiting } = await listMyReplies({ kind: ["reply"], state: "inbox" });
      const listed = (waiting ?? [])
        .map(inboxThreadRow)
        .find((entry) => entry.thread_id === thread);
      if (listed === undefined || listed.kind === "agent")
        throw new Error(`the seed has no Reply ${thread}`);
      await dismissInbox({ seen_replies: { [id]: { version: listed.version } }, threads: [id] });
      done = id;
    } else {
      rows.push({ ...props, approval: "Not requested", id, kind: "reply", text, title });
    }
  }
  for (let index = 0; index < (baseline ? 1 : 2); index++) {
    const title = long(`What is the rollout status on mirror ${index + 1}?`);
    const text = long(`Green on mirror ${index + 1}`);
    const id = agentRowId(await seedAgentThread({ body: title, replies: [text] }));
    rows.push({ id, kind: "agent", text, title });
  }

  let answered: string | undefined;
  if (matrix) {
    const { issue } = await issueFor(3, "Already answered rollout");
    const ask = await createAsk(
      issue.key,
      {
        options: [{ label: "Ship" }, { label: "Hold" }],
        question: long("Do we ship the answered rollout"),
      },
      asSession()
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
    answered = ask.id;
  }

  // The decision block's id is minted by the spec index, not by the issue write.
  await expect
    .poll(async () => {
      const inbox = await getInbox();
      return inbox.filter((ask) => ask.block_id && decisions.has(ask.block_id)).length;
    })
    .toBe(decisions.size);
  for (const ask of await getInbox()) {
    const decision = ask.block_id ? decisions.get(ask.block_id) : undefined;
    if (decision !== undefined) {
      rows.push({
        ...decision,
        author: ask.author.kind === "session" ? THREAD_SESSION.title : ask.author.id,
        id: ask.id,
      });
    }
  }
  expect(rows, "independently seeded items in the compact-row scenario").toHaveLength(
    baseline ? 6 : picture ? 18 : 20
  );
  return { answered, cited: cited?.key, done, rows };
}

export const ROW_HEIGHT = 56;
export const ROW = "[data-inbox-row]";
export const LIST_URL = "/?group=none";
export const PHONE_BLOCK = "[data-inbox-phone-row]";
export const WIDE_BLOCK = "[data-inbox-compact-row]";

const PARTS = {
  age: "[data-inbox-row-age]",
  approval: "[data-inbox-approval]",
  author: "[data-inbox-author]",
  avatar: "[data-inbox-avatar]",
  check: 'input[type="checkbox"]',
  key: "[data-inbox-key]",
  priority: "[data-inbox-priority]",
  status: "[data-inbox-status]",
  text: "[data-inbox-row-text]",
  title: "[data-inbox-row-title]",
  unread: '[aria-label="Unread"]',
  urgency: "[data-inbox-urgency]",
} as const;

interface Part {
  name: string;
  text: string;
  label: string | null;
  left: number;
  right: number;
  height: number;
  line: number;
  room: number;
  ink: number;
  ellipsis: boolean;
  painted: boolean;
}

interface DrawnRow {
  id: string | null;
  box: { top: number; bottom: number; left: number; right: number; height: number };
  threadTitleOffset: number | null;
  blockHeight: number | null;
  measured: Part[];
  columns: (number | null)[];
  chips: string[];
  buttons: string[];
  shortens: { line: string | null; room: number }[];
}

export function compactRowBoxes(page: Page, phone: boolean) {
  return page.getByTestId("inbox-list").evaluate(
    (list, { block, parts, rowSelector, height }) => {
      const words = (element: Element) => {
        const copy = element.cloneNode(true) as Element;
        for (const title of copy.querySelectorAll("svg title")) title.remove();
        return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
      };
      const end = Math.min(list.getBoundingClientRect().bottom, window.innerHeight);
      const rows: DrawnRow[] = [...list.querySelectorAll(rowSelector)].map((row) => {
        const shell = row.querySelector(block);
        const { top, bottom, left, right, height } = row.getBoundingClientRect();
        const lines = ["one", "two"].map((line) =>
          shell?.querySelector(`[data-inbox-row-line="${line}"]`)
        );
        const measured = Object.entries(parts).flatMap(([name, selector]) => {
          const element = shell?.querySelector(selector);
          if (element == null) return [];
          const rect = element.getBoundingClientRect();
          const clip = element.closest("[data-inbox-shortens]")?.getBoundingClientRect();
          const style = getComputedStyle(element);
          if (
            rect.width === 0 ||
            rect.height === 0 ||
            style.clipPath === "inset(50%)" ||
            style.clip === "rect(0px, 0px, 0px)" ||
            (clip !== undefined && rect.top >= clip.bottom - 0.5)
          )
            return [];
          const clippers = [element, ...element.querySelectorAll("*")].filter(
            (each) => each.clientWidth > 0 && getComputedStyle(each).overflowX !== "visible"
          );
          const holder = clippers.reduce(
            (best, each) =>
              each.scrollWidth - each.clientWidth > best.scrollWidth - best.clientWidth
                ? each
                : best,
            clippers[0] ?? element
          );
          const room = holder.clientWidth;
          const ink = holder.scrollWidth;
          const image = element.matches('[role="img"]')
            ? element
            : element.querySelector('[role="img"]');
          const center = (rect.top + rect.bottom) / 2;
          const line =
            lines.findIndex((candidate) => {
              const band = candidate?.getBoundingClientRect();
              return band !== undefined && center >= band.top && center <= band.bottom;
            }) + 1;
          let painted = true;
          for (
            let node: Element | null = element;
            node !== null && node !== row;
            node = node.parentElement
          ) {
            const style = getComputedStyle(node);
            if (Number(style.opacity) < 0.99 || style.visibility !== "visible") painted = false;
          }
          return [
            {
              name,
              label: image?.getAttribute("aria-label") ?? element.getAttribute("aria-label"),
              text: words(element),
              left: rect.left,
              right: rect.right,
              height: rect.height,
              line,
              painted,
              room,
              ink,
              ellipsis:
                ink > room &&
                getComputedStyle(holder).textOverflow === "ellipsis" &&
                getComputedStyle(holder).overflowX !== "visible",
            },
          ];
        });
        const chips = [...row.querySelectorAll("*")]
          .filter((element) => {
            if (element.closest("svg, input") !== null) return false;
            if (
              ![...element.childNodes].some(
                (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
              )
            )
              return false;
            const style = getComputedStyle(element);
            return (
              (style.backgroundColor !== "transparent" &&
                style.backgroundColor !== "rgba(0, 0, 0, 0)") ||
              (Number.parseFloat(style.borderTopWidth) > 0 && style.borderTopStyle !== "none")
            );
          })
          .map(words);
        const titleLink = shell?.querySelector("[data-inbox-row-title] > a");
        const titleBox = titleLink?.getBoundingClientRect();
        const head = lines[0]?.getBoundingClientRect();
        return {
          id: row.getAttribute("data-inbox-row"),
          box: { top, bottom, left, right, height },
          blockHeight: shell?.getBoundingClientRect().height ?? null,
          measured,
          threadTitleOffset:
            titleBox === undefined || head === undefined
              ? null
              : (titleBox.top + titleBox.bottom - head.top - head.bottom) / 2,
          chips,
          columns: ["priority", "urgency"].map(
            (part) =>
              shell?.querySelector(`[data-inbox-${part}-column]`)?.getBoundingClientRect().left ??
              null
          ),
          buttons: [...row.querySelectorAll('button, [role="button"], [data-copy-ref]')].map(
            (button) => button.getAttribute("aria-label") || words(button) || "unnamed button"
          ),
          shortens: [...row.querySelectorAll("[data-inbox-shortens]")].map((element) => ({
            line: element.getAttribute("data-inbox-shortens"),
            room: element.getBoundingClientRect().width,
          })),
        };
      });
      const top = Math.max(0, rows[0]?.box.top ?? end);
      return {
        whole: rows.filter(({ box }) => box.top >= top - 0.5 && box.bottom <= end + 0.5).length,
        capacity: Math.max(0, Math.floor((end - top + 0.5) / height)),
        rows,
      };
    },
    { block: phone ? PHONE_BLOCK : WIDE_BLOCK, parts: PARTS, rowSelector: ROW, height: ROW_HEIGHT }
  );
}

/** Report the broken part, not just that a row differs from an opaque snapshot. */
export function rowFaults(
  row: DrawnRow,
  want: CompactRow,
  phone: boolean,
  touch: boolean
): string[] {
  const faults: string[] = [];
  const checkPart = (ok: boolean, why: string) => {
    if (!ok) faults.push(why);
  };
  const part = (name: keyof typeof PARTS) => row.measured.find((each) => each.name === name);
  const key = part("key");
  const check = part("check");
  const avatar = part("avatar");
  const status = part("status");
  const text = part("text");
  const title = part("title");
  const approval = part("approval");
  checkPart(
    row.blockHeight === ROW_HEIGHT,
    `the two-line block measures ${row.blockHeight} px, not 56`
  );
  checkPart(key?.text === want.key, `the key or document name must read ${want.key ?? "nothing"}`);
  checkPart(
    (status?.label ?? undefined) === want.status && (status === undefined || status.text === ""),
    `the icon must name ${want.status ?? "no status"} without drawing a status word`
  );
  checkPart(
    part("priority")?.text === want.priority,
    `the priority must read ${want.priority ?? "nothing"}`
  );
  checkPart(
    part("urgency")?.text === want.urgency,
    `the urgency must read ${want.urgency ?? "nothing"}`
  );
  checkPart(
    approval?.text === want.approval,
    `the approval mark must read ${want.approval ?? "nothing for a row with no gate"}`
  );
  if (approval !== undefined) {
    checkPart(approval.line === 2, "the approval mark is not on line two");
  }
  checkPart((part("age")?.text.length ?? 0) > 0, "the row draws no age");
  for (const each of row.measured) {
    checkPart(
      each.left >= row.box.left - 0.5 && each.right <= row.box.right + 0.5,
      `${each.name} is outside the row`
    );
    const mayShorten =
      ["author", "text", "title"].includes(each.name) ||
      (each.name === "key" && want.kind === "document");
    checkPart(
      each.ink <= each.room + (mayShorten ? 0 : 1) || (mayShorten && each.ellipsis),
      `${each.name} is cut without a permitted ellipsis`
    );
  }
  const order = (line: number, wanted: (keyof typeof PARTS)[]) => {
    const actual = row.measured
      .filter((each) => each.line === line && wanted.some((name) => name === each.name))
      .sort((a, b) => a.left - b.left)
      .map((each) => each.name);
    const used = wanted.filter((name) => part(name) !== undefined);
    checkPart(
      actual.join() === used.join(),
      `line ${line} draws ${actual.join(", ")} instead of ${used.join(", ")}`
    );
  };
  order(2, ["approval", "text", "age"]);
  if (want.kind === "document") {
    checkPart(
      key !== undefined && key.right - key.left >= 63.5,
      "the document name has less than 64 px"
    );
  }
  const omitted = (line: string) =>
    row.shortens.some((item) => item.line === line && item.room < 40);
  if (!omitted("two")) {
    checkPart(
      text !== undefined && text.height <= 20.5 && text.text.includes(want.text.slice(0, 24)),
      "line two does not show one line of the item's own first text"
    );
    checkPart(
      text !== undefined && !text.text.includes("This second line must not be shown."),
      "line two repeats the rest of the reply"
    );
  }
  if (phone) {
    order(1, ["check", "author", "status", "key", "priority", "urgency"]);
    checkPart(
      check !== undefined && (check.label?.startsWith("Select ") ?? false),
      "no Select checkbox"
    );
    checkPart(
      part("author")?.text === (want.author ?? THREAD_SESSION.title),
      "the row does not show who wrote it"
    );
    checkPart(row.buttons.length === 0, `the phone row holds a button: ${row.buttons.join(", ")}`);
    checkPart(
      row.chips.length === 0,
      `the phone row holds a chip, pill or badge: ${row.chips.join(", ")}`
    );
  } else {
    order(1, ["unread", "status", "key", "title", "priority", "urgency"]);
    checkPart(
      avatar !== undefined && Boolean(avatar.label),
      "the writer's avatar has no kind badge"
    );
    if (touch)
      checkPart(
        check?.painted === true && avatar !== undefined && check.right <= avatar.left + 0.5,
        "the touch checkbox does not stand before the avatar"
      );
    if (want.kind === "reply" || want.kind === "agent") {
      checkPart(part("unread") !== undefined, "the unread thread has no unread mark");
    }
    if (want.title !== undefined && !omitted("one")) {
      const expected = want.kind === "reply" ? want.title.slice(0, 18) : want.title.slice(0, 24);
      checkPart(
        title?.text.includes(expected) === true,
        "line one does not show the title or subject"
      );
      if (want.kind === "reply" || want.kind === "agent") {
        checkPart(
          row.threadTitleOffset !== null && Math.abs(row.threadTitleOffset) <= 0.5,
          `the thread title is off its line's center by ${row.threadTitleOffset} px`
        );
      }
    }
    const moved = row.buttons.filter((name) =>
      /^(Dismiss|Copy reference|Move to Inbox)/.test(name)
    );
    checkPart(moved.length === 0, `the waiting row still holds ${moved.join(", ")}`);
    for (const item of row.shortens) {
      const seen = item.line === "one" ? title : text;
      if (item.room < 39.5)
        checkPart(seen === undefined, `line ${item.line} draws its text in less than 40 px`);
      if (item.room > 40.5)
        checkPart(seen !== undefined, `line ${item.line} omits its text with room to show it`);
    }
  }
  return faults;
}
