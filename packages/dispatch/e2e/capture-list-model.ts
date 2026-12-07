/** The capture driver of the Issues list model's tests (`web/src/features/issues-list/`), not
 *  product source: it writes their fixture, `testdata/list-model.json.gz`, packed and gzipped by
 *  `packListCapture`, and `testdata/retained-event.json`. Run it on a fresh, test-hook-enabled
 *  local harness on loopback, such as one `e2e/harness-up.ts` starts, with that harness's exports
 *  applied. No SQL or reset.
 *
 *  From packages/dispatch:
 *  bun e2e/capture-list-model.ts --server-commit <sha>
 *  First capture the retained event on a separate fresh BASE server, before issue_list existed:
 *  bun e2e/capture-list-model.ts --server-commit <base-sha> --capture-retained
 *  Then run the command above on a fresh HEAD server. Commit both testdata files.
 *
 *  Every base event and head response below comes from the real API, including the system
 *  comment emitted by E39's unlink_children status change. E25 projects changed away in memory.
 */
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { dirname, relative } from "node:path";
import { fileURLToPath } from "node:url";
import type { ListIssuesV2Page } from "../web/src/api/client";
import type { DispatchEvent } from "../web/src/api/types";
import {
  controlSet,
  defaultListAddress,
  type ListAddress,
  listParameters,
} from "../web/src/features/issues-list/list-declaration";
import type { ListIssue } from "../web/src/features/issues-list/list-order";
import {
  type ListModelCapture,
  type ListRefreshCapture,
  packListCapture,
  type RetainedListEventCapture,
} from "../web/src/features/issues-list/list-test-capture";
import * as api from "./api";
import {
  LIST_LABEL as label,
  LIST_READER as login,
  LIST_PROJECTS as projects,
  seedIssuesList,
} from "./issues-list-seed";

type CapturedEventPage = { items: DispatchEvent[] };
const args = process.argv.slice(2);
const commit = args[args.indexOf("--server-commit") + 1];
const output = fileURLToPath(
  new URL("../web/src/features/issues-list/testdata/list-model.json.gz", import.meta.url)
);
const retainedOutput = fileURLToPath(
  new URL("../web/src/features/issues-list/testdata/retained-event.json", import.meta.url)
);
const retainedMode = args.includes("--capture-retained");
if (!args.includes("--server-commit") || !/^[0-9a-f]{12,40}$/.test(commit ?? "")) {
  throw new Error(
    "usage, from packages/dispatch: bun e2e/capture-list-model.ts --server-commit <sha> [--capture-retained], <sha> being the commit the harness's server was built from"
  );
}
if (typeof api.listIssuesV2 !== "function" || typeof api.setProjectVisibility !== "function") {
  throw new Error("Integrate BrowserRows' typed v2 list and visibility helpers before capture");
}
if (!["127.0.0.1", "localhost", "[::1]"].includes(new URL(api.baseUrl).hostname)) {
  throw new Error("Fixture capture writes only to a loopback test harness");
}
// The command as run from packages/dispatch, so the fixture names the committed driver's path and
// no machine's checkout.
const command = `bun ${relative(fileURLToPath(new URL("..", import.meta.url)), import.meta.path)} --server-commit ${commit}${retainedMode ? " --capture-retained" : ""}`;
const commands: string[] = [command];
const refresh: ListRefreshCapture[] = [];
const address = (patch: Partial<ListAddress> = {}): ListAddress => ({
  ...defaultListAddress,
  ...patch,
});
const writer = { login: "alice" };
const patch = (key: string, fields: object) => api.patchIssue(key, fields, writer);
const comment = (key: string) =>
  api.createComment(key, { body: "Real Issues-list fixture comment." }, writer);

async function raw<T>(path: string, as = "alice"): Promise<T> {
  const response = await fetch(`${api.baseUrl}${path}`, {
    headers: await api.userHeaders(as),
    cache: "no-store",
  });
  if (!response.ok) throw new Error(`${path}: ${response.status} ${await response.text()}`);
  commands.push(`GET ${path} as ${as}`);
  return response.json();
}

async function page(view: ListAddress, offset: number, limit = 100): Promise<ListIssuesV2Page> {
  const pairs = listParameters(view).filter(([key]) => key !== "limit");
  const values: Record<string, string | string[] | number | boolean> = {};
  for (const [key, value] of pairs) {
    if (["project", "status", "priority", "label", "without_label", "assignee"].includes(key)) {
      const held = values[key] as string[] | undefined;
      values[key] = [...(held ?? []), value];
    } else values[key] = key === "pinned" ? value === "true" : value;
  }
  const answer = await api.listIssuesV2({ ...values, limit, offset }, { login });
  if (!Object.hasOwn(answer, "visible_projects"))
    throw new Error("The serving server lacks visible_projects; integrate t-server before capture");
  commands.push(
    `GET /api/v2/issues?${new URLSearchParams([...pairs.map(([k, v]) => [k, v]), ["limit", String(limit)], ["offset", String(offset)]])} as ${login}`
  );
  return answer;
}

async function pages(
  view: ListAddress,
  count = Number.POSITIVE_INFINITY
): Promise<ListIssuesV2Page[]> {
  const result: ListIssuesV2Page[] = [];
  for (let offset = 0; result.length < count; offset += 100) {
    const answer = await page(view, offset);
    result.push(answer);
    if (offset + (answer.items?.length ?? 0) >= answer.total) break;
    if ((answer.items?.length ?? 0) === 0) throw new Error("nonterminal empty server page");
  }
  return result;
}

async function rows(view: ListAddress = address()): Promise<ListIssue[]> {
  return (await pages(view)).flatMap((answer) => answer.items ?? []);
}

async function pins(): Promise<string[]> {
  const state = await api.getMyState(login);
  return Object.entries(state)
    .filter(([, value]) => value.pinned)
    .map(([key]) => key);
}

async function many<T>(values: readonly T[], write: (value: T) => Promise<unknown>): Promise<void> {
  let next = 0;
  await Promise.all(
    Array.from({ length: 8 }, async () => {
      while (next < values.length) {
        const value = values[next++]!;
        await write(value);
      }
    })
  );
}

async function place(key: string, ordered: readonly ListIssue[], index: number) {
  const other = ordered.filter((row) => row.key !== key);
  await patch(key, {
    rank: {
      ...(other[index - 1] ? { after: other[index - 1]!.key } : {}),
      ...(other[index] ? { before: other[index]!.key } : {}),
    },
  });
}

async function capture(
  id: string,
  view: ListAddress,
  expectedOffsets: readonly number[],
  write: (before: readonly ListIssuesV2Page[]) => Promise<unknown>,
  select: (event: DispatchEvent) => boolean,
  count = 3
) {
  const before = await pages(view, count);
  const ownPins = await pins();
  const head = await raw<CapturedEventPage>("/api/v2/events?sort=-id&limit=1");
  const afterId = head.items?.[0]?.id ?? 0;
  await write(before);
  const eventPage = await raw<CapturedEventPage>(`/api/v2/events?after=${afterId}&limit=1000`);
  const event = eventPage.items.find(select);
  if (event === undefined) throw new Error(`${id}: the real write produced no matching event`);
  if (
    event.issue_key !== null &&
    event.type !== "user_state.updated" &&
    event.issue_list === undefined
  )
    throw new Error(`${id}: integrate durable issue_list envelopes before capture`);
  const after = await pages(view, before.length);
  refresh.push({
    id,
    address: view,
    pages: before,
    after,
    event,
    expectedOffsets,
    pins: ownPins,
    login,
    command: `${command}; GET /api/v2/events?after=${afterId}&limit=1000; case ${id}`,
  });
}
const owned = (type: DispatchEvent["type"], key: string) => (event: DispatchEvent) =>
  event.type === type && event.issue_key === key;

// This branch runs against an actual pre-envelope server, not a fabricated old event. It
// writes only through the existing API, on its own fresh harness database.
if (retainedMode) {
  await api.createProject({ key: projects.a, name: "Retained list event project" }, writer);
  const issue = await api.createIssue(
    { project: projects.a, title: "Retained list event issue", priority: 2, force: true },
    writer
  );
  const head = await raw<CapturedEventPage>("/api/v2/events?sort=-id&limit=1");
  await comment(issue.key);
  const answer = await raw<CapturedEventPage>(
    `/api/v2/events?after=${head.items[0]!.id}&limit=1000`
  );
  const event = answer.items.find(owned("comment.created", issue.key));
  if (event === undefined || Object.hasOwn(event, "issue_list")) {
    throw new Error(
      "Retained capture requires a server from before the issue_list envelope change"
    );
  }
  const retained: RetainedListEventCapture = {
    source: "dispatch-real-harness",
    serverCommit: commit!,
    capturedAt: new Date().toISOString(),
    command: `${command}; GET /api/v2/events?after=${head.items[0]!.id}&limit=1000`,
    event,
  };
  await mkdir(dirname(retainedOutput), { recursive: true });
  await writeFile(retainedOutput, `${JSON.stringify(retained, null, 2)}\n`);
  console.log(`Captured the real base event to ${retainedOutput}`);
  process.exit(0);
}
const retained = JSON.parse(await readFile(retainedOutput, "utf8")) as RetainedListEventCapture;
if (
  retained.source !== "dispatch-real-harness" ||
  !/^[0-9a-f]{12,40}$/.test(retained.serverCommit) ||
  Object.hasOwn(retained.event, "issue_list") ||
  !retained.command.includes("--capture-retained")
) {
  throw new Error("Capture a real base event with --capture-retained before the head fixtures");
}
// bob signs in once here, as the browser harness's reset makes him a person: the seed's writes
// name him as an assignee, which the server refuses for a login that has not signed in.
await api.getMyState(login);
const seeded = await seedIssuesList({
  shown: 900,
  hidden: 50,
  labelled: 300,
  pins: true,
  claims: true,
});

// Add real Unicode labels before the reference and the 16 order captures. API writes preserve
// the seed's lantern labels; no timestamp or rank string is fabricated for a fixture.
const unicode = ["K", "Σ", "ß", "İ", "I", "a.b[1]"];
await many(
  unicode.map((value, index) => ({ value, key: seeded.issues[index].key })),
  ({ value, key }) => patch(key, { labels_add: [value] })
);
const referenceAnswer = await raw<ListIssue[] | { issues: ListIssue[] }>("/api/v1/issues");
const reference: ListIssue[] = Array.isArray(referenceAnswer)
  ? referenceAnswer
  : referenceAnswer.issues;
const initialPins = await pins();
const orders: ListModelCapture["orders"][number][] = [];
for (const sort of controlSet.sort.options)
  for (const group of controlSet.group.options) {
    const view = address({ sort: sort.value, group: group.value });
    orders.push({ address: view, answer: await page(view, 0, 250) });
  }
const filters: ListModelCapture["filters"][number][] = [];
const filterCases: [string, Partial<ListAddress>][] = [
  ["mine", { view: "mine" }],
  ["triage", { view: "triage" }],
  ["pinned", { view: "pinned" }],
  ["project", { project: [projects.a] }],
  ["hidden project", { project: [projects.c] }],
  ["statuses", { status: ["triage", "todo"] }],
  ["priorities", { priority: ["1", "none"] }],
  ["included labels", { label: [label] }],
  ["excluded labels", { nolabel: [label] }],
  ["AND labels", { label: [label, "k"] }],
  ["include and exclude", { label: [label], nolabel: ["Σ"] }],
  ["assignee me", { assignee: "me" }],
  ["assignee login", { assignee: "carol" }],
  ["assignee none", { assignee: "none" }],
  ["assignee uppercase login", { assignee: "BOB" }],
  ["assignee uppercase ME is a login", { assignee: "ME" }],
  ["assignee uppercase NONE is a login", { assignee: "NONE" }],
  ["assignee Go whitespace", { assignee: "\u0085bob\u0085" }],
  ["assignee BOM is not whitespace", { assignee: "\ufeffbob" }],
  ["label Go whitespace", { label: [`\u0085${label}\u0085`] }],
  ...["k", "K", "σ", "ς", "ss", "ß", "i", "ı", "İ", "a.b[1]"].map(
    (value): [string, Partial<ListAddress>] => [`Unicode ${value}`, { label: [value] }]
  ),
];
for (const [name, fields] of filterCases) {
  const view = address(fields);
  for (const answer of await pages(view))
    filters.push({ name: `${name} offset ${answer.offset}`, address: view, answer });
}

// Supply three triage pages through real writes, then locate every movement by fresh server
// order. Other issues remain outside triage for its unloaded-entry cases.
let all = await rows();
await many(all.slice(0, 340), (row) => patch(row.key, { status: "triage" }));
all = await rows();
let target = all.slice(120, 180).find((row) => row.key.startsWith(`${projects.b}-`))!.key;
await capture(
  "E1",
  address(),
  [100],
  () => patch(target, { title: "Real capture: page one's new title" }),
  owned("issue.updated", target)
);
all = await rows();
target = all[150]!.key;
await capture(
  "E2",
  address(),
  [100],
  () => place(target, all, 170),
  owned("issue.updated", target)
);
all = await rows();
target = all[10]!.key;
await capture(
  "E3",
  address(),
  [0, 100, 200],
  () => place(target, all, 250),
  owned("issue.updated", target)
);
const triage = address({ view: "triage", status: ["triage"] });
all = await rows();
let triageRows = await rows(triage);
target = all.find((row) => row.key.startsWith(`${projects.b}-`) && row.status !== "triage")!.key;
await place(target, triageRows, 150);
await capture(
  "E4",
  triage,
  [100, 200],
  () => patch(target, { status: "triage" }),
  owned("issue.updated", target)
);
const hidden = seeded.issues.find(
  (row) => row.project === projects.c && row.status !== "triage"
)!.key;
await capture(
  "E5",
  triage,
  [],
  () => patch(hidden, { status: "triage" }),
  owned("issue.updated", hidden)
);
all = await rows();
target = all[450]!.key;
await capture(
  "E6",
  address(),
  [],
  () => patch(target, { title: "Real capture: unloaded retitle" }),
  owned("issue.updated", target)
);
all = await rows();
target = all[450]!.key;
await capture("E7", address(), [], () => place(target, all, 600), owned("issue.updated", target));
all = await rows();
await many(all.slice(0, 30), (row) => patch(row.key, { labels_add: ["list-capture-tail"] }));
target = all[all.length - 1]!.key;
await capture(
  "E8",
  address({ label: ["list-capture-tail"] }),
  [0],
  () => patch(target, { labels_add: ["list-capture-tail"] }),
  owned("issue.updated", target)
);
triageRows = await rows(triage);
target = triageRows[160]!.key;
await capture(
  "E9",
  triage,
  [100, 200],
  () => patch(target, { status: "backlog" }),
  owned("issue.updated", target)
);
await capture(
  "E10",
  address({ sort: "-created" }),
  [0, 100, 200],
  () =>
    api.createIssue(
      { project: projects.a, title: "Real capture: newly created issue", force: true },
      writer
    ),
  (event) => event.type === "issue.created"
);
const statusGrouped = address({ group: "status" });
target = (await rows(statusGrouped))[10]!.key;
await capture(
  "E11",
  statusGrouped,
  [0, 100, 200],
  () => patch(target, { status: "done" }),
  owned("issue.closed", target)
);

// The descendant has no own priority. Linking its parent to the priority-owning ancestor
// emits the REAL quiet descendant update for resolved_priority and priority_from.
const grandparent = await api.createIssue(
  { project: projects.a, title: "Real capture priority ancestor", priority: 1, force: true },
  writer
);
const parent = await api.createIssue(
  { project: projects.a, title: "Real capture intermediate parent", force: true },
  writer
);
const child = await api.createIssue(
  {
    project: projects.a,
    parent: parent.key,
    title: "Real capture inherited priority child",
    force: true,
  },
  writer
);
// Keep the changed parent/ancestor outside this view, so its own event cannot shift pages in
// a fixture meant to prove the child's exact interval.
const inheritedLabel = "list-capture-inherited";
// A closed issue (E11's) takes no label write, so it stays out of this view.
await many(
  (await rows()).filter(
    (row) => row.key !== parent.key && row.key !== grandparent.key && row.status !== "done"
  ),
  (row) => patch(row.key, { labels_add: [inheritedLabel] })
);
const inheritedView = address({ label: [inheritedLabel] });
await place(child.key, await rows(inheritedView), 150);
await capture(
  "E12-rank",
  inheritedView,
  [100],
  () => patch(parent.key, { parent: grandparent.key }),
  owned("issue.updated", child.key)
);
await patch(parent.key, { parent: null });
const priorityView = address({
  label: [inheritedLabel],
  priority: ["1", "none"],
  sort: "priority",
});
let priorityRows = await rows(priorityView);
const firstNone = priorityRows.findIndex((row) => row.resolved_priority === null);
if (firstNone < 100 || firstNone >= 200)
  throw new Error(`priority capture needs P1/none boundary in page one, got ${firstNone}`);
await place(child.key, priorityRows, 0);
await capture(
  "E12-priority",
  priorityView,
  [0, 100],
  () => patch(parent.key, { parent: grandparent.key }),
  owned("issue.updated", child.key)
);
const priorityFilter = address({ label: [inheritedLabel], priority: ["1"] });
priorityRows = await rows(priorityFilter);
await place(child.key, priorityRows, 150);
await capture(
  "E12-filter",
  priorityFilter,
  [100],
  () => patch(parent.key, { parent: null }),
  owned("issue.updated", child.key)
);
priorityRows = await rows(priorityView);
await place(child.key, priorityRows, 0);
await capture(
  "E12-group",
  address({ label: [inheritedLabel], priority: ["1", "none"], group: "priority" }),
  [0, 100],
  () => patch(parent.key, { parent: grandparent.key }),
  owned("issue.updated", child.key)
);

all = await rows();
target = all.slice(100, 200).find((row) => row.claim === null && row.status !== "done")!.key;
await capture(
  "E13-claimed",
  address(),
  [100],
  () => api.claimIssue(target, writer),
  owned("issue.claimed", target)
);
await capture(
  "E13-released",
  address(),
  [100],
  () => api.releaseClaim(target, writer),
  owned("issue.released", target)
);
all = await rows();
target = all.slice(400).find((row) => row.claim === null && row.status !== "done")!.key;
await capture(
  "E14",
  address(),
  [],
  () => api.claimIssue(target, writer),
  owned("issue.claimed", target)
);
all = await rows();
target = all.slice(150).find((row) => row.status !== "done")!.key;
await capture("E15", address(), [], () => comment(target), owned("comment.created", target));
const updated = address({ sort: "-updated" });
target = (await rows(updated)).slice(200, 300).find((row) => row.status !== "done")!.key;
await capture(
  "E16",
  updated,
  [0, 100, 200],
  () => comment(target),
  owned("comment.created", target)
);
target = (await rows(updated)).slice(350).find((row) => row.key.startsWith(`${projects.b}-`))!.key;
await capture(
  "E17",
  updated,
  [0, 100, 200],
  () => patch(target, { title: "Real capture unloaded newest update" }),
  owned("issue.updated", target)
);
await capture("E18", updated, [], () => comment(hidden), owned("comment.created", hidden));

all = await rows();
await many(all.slice(0, 420), (row) => api.putIssueState(row.key, { pinned: true }, { login }));
const pinned = address({ view: "pinned" });
const ownPins = new Set(await pins());
target = all.find((row) => !ownPins.has(row.key))!.key;
// A pin's user_state.updated is the project's event: it names the person, not the issue.
const pinBy = (who: string) => (event: DispatchEvent) => {
  if (event.type !== "user_state.updated") return false;
  const payload: unknown = event.payload;
  const by =
    payload !== null && typeof payload === "object" && "login" in payload
      ? String(payload.login)
      : "";
  return by.toLowerCase() === who.toLowerCase();
};
await capture(
  "E19",
  pinned,
  [0, 100, 200],
  () => api.putIssueState(target, { pinned: true }, { login }),
  pinBy(login)
);
target = (await rows(pinned))[20]!.key;
await capture(
  "E20",
  pinned,
  [0, 100, 200],
  () => api.putIssueState(target, { pinned: false }, { login }),
  pinBy(login)
);
target = all[600]!.key;
await capture(
  "E21",
  pinned,
  [],
  () => api.putIssueState(target, { pinned: true }, writer),
  pinBy(writer.login)
);
await capture(
  "E22",
  address(),
  [0, 100, 200],
  () => api.setProjectVisibility(projects.b, "private", writer),
  (event) => event.type === "project.access_changed"
);
await api.setProjectVisibility(projects.b, "public", writer);
await capture(
  "E23",
  address(),
  [0],
  () => api.createProject({ key: "DELTA", name: "Real capture new project" }, writer),
  (event) => event.type === "project.created"
);
await capture(
  "E24",
  address(),
  [],
  () => api.putProjectDefaultRepository(projects.a, "example/list-capture", writer),
  (event) => event.type === "project.updated"
);
all = await rows();
target = all[150]!.key;
await capture(
  "E25",
  address(),
  [0, 100],
  () => place(target, all, 50),
  owned("issue.updated", target)
);

const labelledUpdated = address({ label: [label], sort: "-updated" });
target = (await rows(labelledUpdated)).slice(200).find((row) => row.status !== "done")!.key;
await capture(
  "E31",
  labelledUpdated,
  [0, 100],
  () => comment(target),
  owned("comment.created", target),
  2
);
target = (await rows(updated)).find(
  (row) => row.status !== "done" && !(row.labels ?? []).includes(label)
)!.key;
await capture(
  "E32",
  labelledUpdated,
  [],
  () => comment(target),
  owned("comment.created", target),
  2
);
for (const kind of ["message", "ask", "claim"] as const) {
  target = (await rows(updated))
    .slice(350)
    .find(
      (row) =>
        row.key.startsWith(`${projects.b}-`) &&
        row.status !== "done" &&
        (kind !== "claim" || row.claim === null)
    )!.key;
  await capture(
    kind === "claim" ? "updated-claim" : `E17-${kind}`,
    updated,
    [0, 100, 200],
    () =>
      kind === "message"
        ? api.createMessage(target, { body: "Real capture issue message" }, writer)
        : kind === "ask"
          ? api.createAsk(target, { question: "Which real captured answer applies?" }, writer)
          : api.claimIssue(target, writer),
    owned(
      kind === "message" ? "message.created" : kind === "ask" ? "ask.opened" : "issue.claimed",
      target
    )
  );
}
const pinnedUpdated = address({ view: "pinned", sort: "-updated" });
target = (await rows(pinnedUpdated)).slice(300).find((row) => row.status !== "done")!.key;
await capture(
  "E35-pinned",
  pinnedUpdated,
  [0, 100, 200],
  () => comment(target),
  owned("comment.created", target)
);
const nowPins = new Set(await pins());
target = (await rows()).find((row) => row.status !== "done" && !nowPins.has(row.key))!.key;
await capture(
  "E35-unpinned",
  pinnedUpdated,
  [],
  () => comment(target),
  owned("comment.created", target)
);

const mine = address({ view: "mine", assignee: "me" });
all = await rows();
target = all.find((row) => row.status !== "done" && row.assignee === "carol")!.key;
await place(target, await rows(mine), 150);
await capture(
  "filter-assignee-enter",
  mine,
  [100, 200],
  () => patch(target, { assignee: login }),
  owned("issue.updated", target)
);
target = (await rows(mine))[150]!.key;
await capture(
  "filter-assignee-exit",
  mine,
  [100, 200],
  () => patch(target, { assignee: "carol" }),
  owned("issue.updated", target)
);
const labelled = address({ label: [label] });
target = (await rows(labelled))[150]!.key;
await capture(
  "filter-label-exit",
  labelled,
  [100, 200],
  () => patch(target, { labels: [] }),
  owned("issue.updated", target)
);
const ownPriority = address({ sort: "priority" });
priorityRows = await rows(ownPriority);
target = priorityRows.find((row) => row.priority === 1 && row.parent === null)!.key;
await place(target, priorityRows, 0);
await capture(
  "E38",
  ownPriority,
  [0, 100],
  () => patch(target, { priority: 0 }),
  owned("issue.updated", target)
);

// A missing envelope priority is resolved by these events' full issue payloads. Exact
// middle-page entry/exit and bounded-group placement must not become an all-pages refresh.
const onePriority = address({ priority: ["1"] });
priorityRows = await rows(onePriority);
target = (await rows()).find((row) => row.status !== "done" && row.resolved_priority === 3)!.key;
await place(target, priorityRows, 150);
await capture(
  "priority-payload-entry",
  onePriority,
  [100],
  () => patch(target, { priority: 1 }),
  owned("issue.updated", target)
);
target = (await rows(onePriority))[150]!.key;
await capture(
  "priority-payload-exit",
  onePriority,
  [100],
  () => patch(target, { priority: 3 }),
  owned("issue.updated", target)
);
priorityRows = await rows(onePriority);
target = (await rows()).find((row) => row.status !== "done" && row.resolved_priority === null)!.key;
await place(target, priorityRows, 160);
await capture(
  "priority-null-excluded",
  onePriority,
  [],
  () => place(target, priorityRows, 150),
  owned("issue.updated", target)
);
target = (await rows()).find(
  (row) => row.status !== "done" && row.priority === 3 && !(row.labels ?? []).includes(label)
)!.key;
await capture(
  "priority-payload-nonmatching-label",
  address({ priority: ["1"], label: [label], sort: "-updated" }),
  [],
  () => patch(target, { priority: 1 }),
  owned("issue.updated", target)
);

// A real 300-row subset with three 100-row status groups. No parent chain or timestamp is
// written by hand: roots with no children are updated through the existing API.
all = await rows();
const parents = new Set(all.flatMap((row) => (row.parent === null ? [] : [row.parent])));
const bounded = all
  .filter((row) => row.parent === null && !parents.has(row.key) && row.status !== "done")
  .slice(0, 300);
if (bounded.length !== 300)
  throw new Error("bounded priority capture needs 300 independent real roots");
await many(
  bounded.map((row, index) => ({ row, index })),
  ({ row, index }) =>
    patch(row.key, {
      status: ["triage", "backlog", "todo"][Math.floor(index / 100)],
      priority: [1, 2, 3, null][index % 4],
      labels_add: ["list-capture-uncertainty"],
    })
);
const boundedStatus = address({
  label: ["list-capture-uncertainty"],
  group: "status",
  sort: "priority",
});
target = (await rows(boundedStatus)).slice(100, 200).find((row) => row.priority === 3)!.key;
await capture(
  "priority-payload-bounded-group",
  boundedStatus,
  [100],
  () => patch(target, { priority: 1 }),
  owned("issue.updated", target)
);
const boundedPriority = address({
  label: ["list-capture-uncertainty"],
  group: "priority",
  sort: "-updated",
});
target = (await rows(boundedPriority))
  .slice(200)
  .find((row) => row.resolved_priority === null)!.key;
await capture(
  "priority-null-bounded-group",
  boundedPriority,
  [200],
  () => comment(target),
  owned("comment.created", target)
);
// E29/E30: actual secondary-event membership in the fixed Triage view.
all = await rows();
let parentKeys = new Set(all.flatMap((row) => (row.parent === null ? [] : [row.parent])));
let independent = all.filter(
  (row) => row.parent === null && !parentKeys.has(row.key) && row.status !== "done"
);
await many(independent.slice(0, 360), (row) => patch(row.key, { status: "triage" }));
const triageUpdated = address({ view: "triage", status: ["triage"], sort: "-updated" });
target = (await rows(triageUpdated))
  .slice(300)
  .find((row) => row.key.startsWith(`${projects.b}-`))!.key;
await capture(
  "E29",
  triageUpdated,
  [0, 100, 200],
  () => comment(target),
  owned("comment.created", target)
);
target = (await rows()).find(
  (row) => row.key.startsWith(`${projects.b}-`) && row.status !== "triage" && row.status !== "done"
)!.key;
await patch(target, { status: "todo" });
await capture("E30", triageUpdated, [], () => comment(target), owned("comment.created", target));

// E33: leave a reader-assigned issue unloaded; another person's issue cannot enter Mine.
all = await rows();
await many(
  all.filter((row) => row.status !== "done" && row.assignee !== login).slice(0, 40),
  (row) => patch(row.key, { assignee: login })
);
const mineUpdated = address({ view: "mine", assignee: "me", sort: "-updated" });
target = (await rows(mineUpdated)).slice(300).find((row) => row.status !== "done")!.key;
await capture(
  "E33-bob",
  mineUpdated,
  [0, 100, 200],
  () => comment(target),
  owned("comment.created", target)
);
target = (await rows()).find((row) => row.status !== "done" && row.assignee === "carol")!.key;
await capture(
  "E33-carol",
  mineUpdated,
  [],
  () => comment(target),
  owned("comment.created", target)
);

// E34/E36: ordinary comments carry known priority; priority writes instead use their full
// issue payload. In particular, the priority-2 write must send NO request in a priority-0 view.
all = await rows();
parentKeys = new Set(all.flatMap((row) => (row.parent === null ? [] : [row.parent])));
independent = all.filter(
  (row) => row.parent === null && !parentKeys.has(row.key) && row.status !== "done"
);
await many(independent.slice(0, 350), (row) => patch(row.key, { priority: 0 }));
const p0Updated = address({ priority: ["0"], sort: "-updated" });
target = (await rows(p0Updated)).slice(300).find((row) => row.status !== "done")!.key;
await capture(
  "E34-0",
  p0Updated,
  [0, 100, 200],
  () => comment(target),
  owned("comment.created", target)
);
target = (await rows()).find((row) => row.status !== "done" && row.resolved_priority === null)!.key;
await capture("E34-null", p0Updated, [], () => comment(target), owned("comment.created", target));
target = (await rows()).find((row) => row.status !== "done" && row.priority === 2)!.key;
await capture(
  "E36-0",
  p0Updated,
  [0, 100, 200],
  () => patch(target, { priority: 0 }),
  owned("issue.updated", target)
);
target = (await rows()).find((row) => row.status !== "done" && row.priority === 1)!.key;
await capture(
  "E36-2",
  p0Updated,
  [],
  () => patch(target, { priority: 2 }),
  owned("issue.updated", target)
);

// E37: both the parent and its inheriting child leave page one; page zero is unchanged.
const p0Parent = await api.createIssue(
  { project: projects.a, title: "E37 real priority parent", priority: 0, force: true },
  writer
);
const p0Child = await api.createIssue(
  { project: projects.a, parent: p0Parent.key, title: "E37 real inheriting child", force: true },
  writer
);
const p0Rank = address({ priority: ["0"] });
await place(p0Child.key, await rows(p0Rank), 150);
await place(p0Parent.key, await rows(p0Rank), 160);
await capture(
  "E37",
  p0Rank,
  [100, 200],
  () => patch(p0Parent.key, { priority: 2 }),
  owned("issue.updated", p0Child.key)
);

// E39–E41 use one raw status-change unlink response. CHILD inherits P0 from P and carries L.
// Prepare both before touching the window rows so neither issue is loaded when the request
// runs. The child's helper comment and P's child.removed are captured without editing fields.
const unlinkParent = await api.createIssue(
  { project: projects.b, title: "Real unlink parent P", priority: 0, force: true },
  writer
);
const unlinkChild = await api.createIssue(
  {
    project: projects.b,
    parent: unlinkParent.key,
    title: "Real inherited-priority CHILD",
    priority: null,
    labels: [label],
    force: true,
  },
  writer
);
await patch(unlinkChild.key, { status: "triage" });
const labelZ = "list-capture-unlink-z";
all = await rows();
parentKeys = new Set(all.flatMap((row) => (row.parent === null ? [] : [row.parent])));
independent = all
  .filter((row) => row.parent === null && !parentKeys.has(row.key) && row.status !== "done")
  .slice(0, 660);
if (independent.length !== 660) throw new Error("E39 needs 660 independent real issues");
await many(
  independent.map((row, index) => ({ row, index })),
  ({ row, index }) =>
    patch(row.key, {
      priority: 0,
      status: index < 330 ? "triage" : "todo",
      labels_add: ["list-capture-unlink-window", index < 330 ? label : labelZ],
    })
);
const unknownMatch = address({ priority: ["0"], status: ["triage"], sort: "-updated" });
const unknownNoMatch = address({ priority: ["0"], status: ["todo"], sort: "-updated" });
const labelNoMatch = address({ label: [labelZ], sort: "-updated" });
const unknownBefore = await pages(unknownMatch, 3);
const otherBefore = await pages(unknownNoMatch, 3);
const labelBefore = await pages(labelledUpdated, 3);
const labelOtherBefore = await pages(labelNoMatch, 3);
const parentPagesBefore = await pages(p0Updated, 3);
target = unlinkChild.key;
if (
  unknownBefore.flatMap((page) => page.items ?? []).some((row) => row.key === target) ||
  labelBefore.flatMap((page) => page.items ?? []).some((row) => row.key === target) ||
  parentPagesBefore.flatMap((page) => page.items ?? []).some((row) => row.key === unlinkParent.key)
) {
  throw new Error("The real unlink capture requires both P and CHILD to be unloaded");
}
const parentBefore = await api.getIssue(unlinkParent.key, writer);
const childBefore = await api.getIssue(unlinkChild.key, writer);
commands.push(
  `GET /api/v1/issues/${unlinkParent.key} as ${writer.login}`,
  `GET /api/v1/issues/${unlinkChild.key} as ${writer.login}`
);
if (
  parentBefore.parent !== null ||
  parentBefore.priority !== 0 ||
  parentBefore.resolved_priority !== 0 ||
  childBefore.parent !== unlinkParent.key ||
  childBefore.priority !== null ||
  childBefore.resolved_priority !== 0 ||
  !childBefore.labels?.includes(label) ||
  childBefore.labels?.includes(labelZ)
) {
  throw new Error(
    "The real unlink seed requires root P at P0 and CHILD inheriting P0 with L, not Z"
  );
}
const unlinkPins = await pins();
const unlinkHead = await raw<CapturedEventPage>("/api/v2/events?sort=-id&limit=1");
const unlinkPath = `/api/v1/issues/${unlinkParent.key}/status-change`;
const unlinkInput = { status: "done", unlink_children: true } as const;
await api.changeIssueStatus(unlinkParent.key, unlinkInput, writer);
const unlinkEvents = await raw<CapturedEventPage>(
  `/api/v2/events?after=${unlinkHead.items[0]!.id}&limit=250`
);
const unlinkComment = unlinkEvents.items.find(owned("comment.created", target));
if (
  unlinkComment === undefined ||
  unlinkComment.issue_list == null ||
  Object.hasOwn(unlinkComment.issue_list, "resolved_priority")
) {
  throw new Error(
    "E39 requires the real unlink helper comment with priority omitted by its WriteBatch"
  );
}
if (
  unlinkComment.type !== "comment.created" ||
  !unlinkComment.payload.body?.includes("Dispatch removed this issue from ")
) {
  throw new Error("E39 selected no real unlink helper comment");
}
const parentRemoval = unlinkEvents.items.find(owned("child.removed", unlinkParent.key));
if (
  parentRemoval?.type !== "child.removed" ||
  parentRemoval.payload.child_key !== unlinkChild.key ||
  parentRemoval.issue_list == null ||
  Object.hasOwn(parentRemoval.issue_list, "resolved_priority") ||
  parentRemoval.issue_list.status !== parentBefore.status ||
  parentRemoval.issue_list.assignee !== parentBefore.assignee ||
  JSON.stringify(parentRemoval.issue_list.labels) !== JSON.stringify(parentBefore.labels ?? [])
) {
  throw new Error("E41 requires the unchanged old-parent snapshot on the raw marked child.removed");
}
if (
  unlinkEvents.items.some(
    (event) =>
      event.issue_key === unlinkParent.key &&
      event.id <= parentRemoval.id &&
      (event.type === "issue.created" ||
        event.type === "issue.updated" ||
        event.type === "issue.closed")
  )
) {
  throw new Error("E41's old parent must have no own issue write before child.removed");
}
const sourceWrite: NonNullable<ListRefreshCapture["sourceWrite"]> = {
  method: "POST",
  path: unlinkPath,
  input: unlinkInput,
  parentBefore,
  childBefore,
  labelL: label,
  labelZ,
  events: unlinkEvents.items,
};
const unlinkCommand = `${command}; GET /api/v1/issues/${unlinkParent.key}; GET /api/v1/issues/${unlinkChild.key}; POST ${unlinkPath} ${JSON.stringify(unlinkInput)}; GET /api/v2/events?after=${unlinkHead.items[0]!.id}&limit=250; seed P=${unlinkParent.key} CHILD=${unlinkChild.key} L=${label} Z=${labelZ}`;
for (const [id, view, before, expectedOffsets] of [
  ["E39-matching", unknownMatch, unknownBefore, [0, 100, 200]],
  ["E39-nonmatching", unknownNoMatch, otherBefore, []],
  ["E40-L", labelledUpdated, labelBefore, [0, 100, 200]],
  ["E40-Z", labelNoMatch, labelOtherBefore, []],
  ["E41", p0Updated, parentPagesBefore, [0, 100, 200]],
] as const) {
  refresh.push({
    id,
    address: view,
    pages: before,
    after: await pages(view, before.length),
    event: id === "E41" ? parentRemoval : unlinkComment,
    sourceWrite,
    expectedOffsets,
    pins: unlinkPins,
    login,
    command: unlinkCommand,
  });
}

const retainedPages = await pages(address(), 3);
refresh.push({
  id: "retained-no-envelope",
  address: address(),
  pages: retainedPages,
  after: retainedPages,
  event: retained.event,
  retained: true,
  expectedOffsets: [],
  pins: await pins(),
  login,
  command: retained.command,
});

const captured: ListModelCapture = {
  source: "dispatch-real-harness",
  serverCommit: commit!,
  capturedAt: new Date().toISOString(),
  commands,
  login,
  retained,
  pins: initialPins,
  reference,
  orders,
  filters,
  refresh,
};
await mkdir(dirname(output!), { recursive: true });
await writeFile(output!, packListCapture(captured));
console.log(
  `Captured ${orders.length} real sort/group answers, ${filters.length} filtered pages and ${refresh.length} event transitions to ${output}`
);
