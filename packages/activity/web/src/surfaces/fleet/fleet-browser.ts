import assert from "node:assert/strict";
import { join } from "node:path";
import { createServer } from "vite";
import type {
  Fleet,
  FleetRow,
  FleetTree,
  FleetTreeRow,
} from "../../../../server/surfaces/fleet/contract";
import type { Receipt, Scope } from "../../../../shared/contract";

const from = "2026-01-01T12:00:00.000Z";
const to = "2026-01-02T12:00:00.000Z";
const old = "2026-01-02T08:00:00.000Z";
const read = "2026-01-02T08:30:00.000Z";
const generation = "fixture-generation";
const root: FleetTreeRow = {
  host: "archive-host",
  id: "root-901",
  title: "Fleet fixture ancestor",
  parent: null,
  launchRead: true,
  firstEvent: { at: from, kind: "user" },
  starter: { at: from, kind: "scheduled" },
  hasChildren: true,
};
const { host, id, title } = root;
const stale: FleetRow = {
  host: "pod-17",
  id: "session-901",
  title: "Investigate the stuck build",
  kind: "pod",
  registration: "live",
  node: "worker-2",
  cpu: "4",
  memory: "16 GiB",
  issueKeys: ["TEST-1"],
  transcript: "matched",
  activity: { at: old, kind: "tool_result" },
  call: {
    at: old,
    tool: "get-job",
    firstAt: from,
    repeats: 4,
    arguments: { kind: "text", fields: 0 },
  },
  launchRead: true,
  firstEvent: { at: from, kind: "assistant" },
  starter: null,
  parent: { host, id, title },
  importHost: host,
  tree: true,
  treeUnread: 3,
};
const boxRow: FleetRow = {
  host: "build-box",
  id: "session-902",
  title: "Check the build worker",
  kind: "box",
  registration: "live",
  node: null,
  cpu: null,
  memory: null,
  issueKeys: ["TEST-2"],
  transcript: "matched",
  activity: { at: from, kind: "assistant" },
  call: null,
  launchRead: true,
  firstEvent: null,
  starter: null,
  parent: null,
  importHost: "build-box",
  tree: false,
  treeUnread: 0,
};
const missing: FleetRow = {
  ...boxRow,
  host: "pod-unknown",
  id: "session-903",
  title: "Read missing import",
  kind: "pod",
  activity: null,
  transcript: "none",
  importHost: null,
  call: {
    at: "2026-01-01T11:00:00.000Z",
    tool: "old-check",
    firstAt: null,
    repeats: null,
    arguments: { kind: "none", fields: 0 },
  },
};
const podOnly: FleetRow = {
  ...missing,
  host: "pod-spare",
  id: "pod-spare",
  title: "Session pod with no live session",
  registration: "none",
  node: "worker-3",
  cpu: "2",
  memory: "4Gi",
  call: null,
};
const branch: FleetTreeRow = {
  host,
  id: "branch-901",
  title: "Fleet fixture helper",
  parent: { host, id, title },
  launchRead: false,
  firstEvent: null,
  starter: null,
  hasChildren: true,
};
const leaf: FleetTreeRow = {
  host: "helper-host",
  id: "leaf-901",
  title: "Fleet fixture nested helper",
  parent: { host, id: branch.id, title: branch.title },
  launchRead: true,
  firstEvent: { at: from, kind: "user" },
  starter: { at: from, kind: "agent" },
  hasChildren: false,
};
// The store's title can be older than the registry's: the selected session shows the roster's.
const selectedNode: FleetTreeRow = {
  host,
  id: "session-901",
  title: "Recorded title of the stuck build",
  parent: { host, id, title },
  launchRead: true,
  firstEvent: null,
  starter: null,
  hasChildren: false,
};
const requests: URL[] = [];
const evidence = process.argv[2];

function respond(url: URL): { status: number; body: unknown } {
  requests.push(url);
  const p = url.searchParams;
  const selected = p.get("root");
  const project = p.get("project");
  const all = p.get("scope") === "all";
  const empty = selected === "TEST-999";
  const scope: Scope = all
    ? { kind: "all" }
    : project
      ? { kind: "project", project }
      : { kind: "roots", roots: [selected!, ...p.getAll("related")] };
  const receipt: Receipt = {
    scope,
    window: { from, to },
    generation,
    publishedAt: to,
    refreshError: null,
    label: all ? "All projects" : project ? `${project} project` : selected!,
    coverage: [
      { source: "Fleet imports", host: null, state: "partial", through: old, detail: null },
    ],
  };
  const invalid = (message: string, code = "fixture_request", status = 400) => ({
    status,
    body: { error: { code, message } },
  });
  const cursor = p.get("cursor");
  if (p.get("from") !== from || p.get("to") !== to) return invalid("Preserve the selected window.");
  if (
    !all &&
    project !== "TEST" &&
    !empty &&
    (selected !== "TEST-1" || p.get("related") !== "TEST-2")
  )
    return invalid("Preserve the selected issue scope.");
  if ((cursor || url.pathname === "/api/fleet/tree") && p.get("generation") !== generation)
    return invalid("Use the roster generation.", "stale_generation", 409);
  if (url.pathname === "/api/fleet") {
    if (cursor && (!all || cursor !== "session-page-2")) return invalid("Unknown roster cursor.");
    // The first extra row's transcript was read only in part, and neither value was read.
    const extra = (i: number): FleetRow => ({
      ...boxRow,
      id: `extra-${i}`,
      title: `Roster fixture ${i}`,
      ...(i === 0 ? { transcript: "partial", activity: null, call: null } : {}),
    });
    const order = p.get("order") === "latest" ? "latest" : "silence";
    const first =
      order === "latest" ? [boxRow, stale, missing, podOnly] : [stale, boxRow, missing, podOnly];
    const body: Fleet = {
      receipt,
      observedAt: to,
      order,
      repeatWindow: { from, to },
      rosterState: "complete",
      counts: empty
        ? { sessions: 0, noSession: 0, noTranscript: 0, unlinked: 0 }
        : { sessions: all ? 50 : 3, noSession: 1, noTranscript: 1, unlinked: 0 },
      hosts: empty
        ? []
        : [
            {
              host: "archive-host",
              importStarted: read,
              newestRecord: old,
              stale: true,
              sessions: 1,
            },
            {
              host: "build-box",
              importStarted: to,
              newestRecord: to,
              stale: false,
              sessions: all ? 49 : 1,
            },
          ],
      sessions: {
        rows: empty
          ? []
          : cursor
            ? [extra(46)]
            : [...first, ...(all ? Array.from({ length: 46 }, (_, i) => extra(i)) : [])],
        next: all && !cursor ? "session-page-2" : null,
      },
    };
    return { status: 200, body };
  }
  if (
    url.pathname !== "/api/fleet/tree" ||
    empty ||
    p.get("host") !== stale.host ||
    p.get("session") !== stale.id
  )
    return invalid("Use the selected placement.");
  const branchId = p.get("branchSession");
  const branchHost = p.get("branchHost");
  if ((branchId || branchHost) && (branchId !== branch.id || branchHost !== branch.host))
    return invalid("Use both parts of the branch key.");
  if (cursor && (!branchId || cursor !== "branch-page-2")) return invalid("Unknown child cursor.");
  const body: FleetTree = {
    receipt,
    root,
    spend: project
      ? { usd: null, pricedMembers: 0, members: 4, unread: 1, responses: 0, window: { from, to } }
      : { usd: 0, pricedMembers: 1, members: 4, unread: 0, responses: 3, window: { from, to } },
    children: branchId
      ? {
          rows: cursor ? [{ ...leaf, id: "leaf-902", title: "Fleet fixture last helper" }] : [leaf],
          next: cursor ? null : "branch-page-2",
        }
      : { rows: [branch, selectedNode], next: null },
  };
  return { status: 200, body };
}

const server = await createServer({
  // The check needs no reload, and a box out of inotify watches would stop it.
  server: { host: "127.0.0.1", watch: null },
  plugins: [
    {
      name: "fleet-http-fixture",
      configureServer(vite) {
        vite.middlewares.use((request, response, next) => {
          const url = new URL(request.url ?? "/", "http://fixture.test");
          if (!url.pathname.startsWith("/api/")) return next();
          const { status, body } = respond(url);
          response.writeHead(status, { "content-type": "application/json" });
          response.end(JSON.stringify(body));
        });
      },
    },
  ],
});
const session = `activity-fleet-${process.pid}`;
async function browser(...args: string[]) {
  const child = Bun.spawn(["agent-browser", "--session", session, ...args], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const [output, error, status] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  assert.equal(status, 0, `${args.join(" ")}: ${error || output}`);
  return output.trim();
}
const text = (value: string) => browser("wait", "--timeout", "10000", "--text", value);
const click = (name: string) =>
  browser("find", "role", "button", "click", "--name", name, "--exact");
const evaluate = async (script: string): Promise<unknown> =>
  JSON.parse(await browser("eval", script));
const treeRequests = () => requests.filter((url) => url.pathname === "/api/fleet/tree");
const base = `from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`;
let browserOpened = false;
try {
  await server.listen(0);
  const address = server.httpServer?.address();
  assert(address && typeof address !== "string", "Vite must listen on a loopback port");
  const origin = `http://127.0.0.1:${address.port}`;
  await browser("open");
  browserOpened = true;
  await browser("set", "viewport", "1280", "800");
  await browser("open", `${origin}/fleet?root=TEST-1&related=TEST-2&${base}`);
  await browser("wait", "h1");
  assert.equal(await evaluate('document.querySelector("main h1").textContent'), "Live fleet");
  await text(stale.title);
  assert.equal(treeRequests().length, 0, "No tree fetch before opening a row");
  const table = "document.querySelector('table[aria-label=\"Live sessions\"]')";
  const row = (title: string) =>
    `[...${table}.querySelectorAll('tr.fleet-row')].find(row => row.textContent.includes(${JSON.stringify(title)}))`;
  const roster = (title: string) => evaluate(`${row(title)}.textContent`);
  assert.match(
    String(await roster(stale.title)),
    /Tool result.*Last imported record.*TEST-1.*pod-17.*archive-host.*get-job.*4 repeats.*Recorded parent: Fleet fixture ancestor.*First recorded event: Assistant output/s
  );
  assert.equal(String(await roster(stale.title)).includes("Started by"), false);
  assert.match(
    String(await roster(boxRow.title)),
    /Assistant output.*Last imported record.*No launch record/s
  );
  assert.match(
    String(await roster(missing.title)),
    /No imported transcript.*old-check.*Repeat count unknown/s
  );
  assert.match(
    String(await roster(podOnly.title)),
    /No live session registered.*Session pod with no live session.*Node worker-3 · CPU 2 · 4Gi.*No call recorded/s
  );
  await text("3 observed sessions · 1 pod with no live session · 1 with no imported transcript");
  assert.match(
    String(await evaluate(`${row(stale.title)}?.querySelector('[data-tree-unread]')?.textContent`)),
    /\b3\b/,
    "A launch tree that is not read whole says how many members are left"
  );
  assert.equal(
    await evaluate(`${row(stale.title)}?.querySelector('[data-arguments="text"]') !== null`),
    true,
    "The call's command text is not shown"
  );
  assert.equal(
    await evaluate(
      "/\\b(quiet|idle)\\b|None recorded|Started by: Unknown/i.test(document.querySelector('main').textContent)"
    ),
    false,
    "No idle verdict and no unknown launch labels"
  );
  assert.equal(
    await evaluate("document.querySelector('details.fleet-explainer')?.open"),
    false,
    "The explainer starts collapsed"
  );
  await text("Data from archive-host may be behind.");
  assert.equal(
    await evaluate("document.querySelectorAll('.fleet-behind').length"),
    1,
    "One notice per host that may be behind"
  );
  assert.equal(
    await evaluate(
      `(() => { const t = document.querySelector('main').textContent; const h = t.indexOf('How far each host'); const r = t.indexOf(${JSON.stringify(stale.title)}); return h >= 0 && r >= 0 && h < r; })()`
    ),
    true,
    "The host section comes before the roster"
  );
  await click("Newest record first");
  await browser(
    "wait",
    "--timeout",
    "10000",
    "--fn",
    `${row(boxRow.title)}?.getAttribute('aria-rowindex') === '2'`
  );
  assert.equal(await evaluate('new URLSearchParams(location.search).get("order")'), "latest");
  assert.equal(requests.at(-1)?.searchParams.get("order"), "latest");
  await click("Furthest behind first");
  await browser(
    "wait",
    "--timeout",
    "10000",
    "--fn",
    `${row(stale.title)}?.getAttribute('aria-rowindex') === '2'`
  );
  assert.equal(await evaluate('new URLSearchParams(location.search).has("order")'), false);
  const open = `Open launch tree for ${stale.title}`;
  const close = `Close launch tree for ${stale.title}`;
  await click(open);
  await text(branch.title);
  assert.equal(
    await evaluate(
      `[...document.querySelectorAll('.fleet-tree .fleet-member-heading')].find(h => h.textContent.includes('Selected session'))?.querySelector('strong')?.textContent ?? null`
    ),
    stale.title
  );
  assert.equal(
    await evaluate(`document.body.textContent.includes(${JSON.stringify(selectedNode.title)})`),
    false
  );
  await text("1 of 4 sessions priced · 3 priced responses");
  await text("$0.00");
  assert.equal(treeRequests().length, 1, "Opening a row loads only the initial level");
  await click(`Expand ${branch.title}`);
  await text(leaf.title);
  assert.equal(
    await evaluate(
      `['agent', 'scheduled'].every(kind => document.querySelector('.fleet-tree [data-starter="' + kind + '"]'))`
    ),
    true,
    "The tree shows each attributed starter"
  );
  assert.equal(
    await evaluate(`document.querySelectorAll('.fleet-tree [data-launch="unread"]').length`),
    1,
    "A member whose first record is not read yet says so"
  );
  assert.equal(treeRequests().at(-1)?.searchParams.get("branchHost"), branch.host);
  assert.equal(treeRequests().at(-1)?.searchParams.get("branchSession"), branch.id);
  await click(`Load more children of ${branch.title}`);
  await text("Fleet fixture last helper");
  assert.equal(treeRequests().at(-1)?.searchParams.get("cursor"), "branch-page-2");
  await click(`Collapse ${branch.title}`);
  assert.equal(
    await evaluate(`document.body.textContent.includes(${JSON.stringify(leaf.title)})`),
    false
  );
  await click(`Expand ${branch.title}`);
  await text("Fleet fixture last helper");
  assert.equal(treeRequests().length, 3, "Reopening a branch reuses both cached pages");
  if (evidence) await browser("screenshot", join(evidence, "fleet-desktop.png"));
  await click(close);
  await click(open);
  await text(branch.title);
  assert.equal(treeRequests().length, 3, "Reopening the launch tree reuses its cached response");
  assert.equal(treeRequests()[0]?.searchParams.get("root"), "TEST-1");
  await click("All fleet");
  await text("50 observed sessions");
  assert.match(
    String(await roster("Roster fixture 0")),
    /unknown.*unknown/is,
    "A partly read transcript shows the record and the call as unknown, not as absent"
  );
  assert.equal(await evaluate('new URLSearchParams(location.search).get("scope")'), "all");
  assert.equal(
    await evaluate(
      `(() => {const t = ${table}; return t.getAttribute('aria-rowcount') === '52' && t.querySelectorAll('tr.fleet-row').length < 30;})()`
    ),
    true
  );
  // Rows measured while the page scrolls move the button, so bring it to the middle first.
  await evaluate(
    "(() => { [...document.querySelectorAll('button')].find(b => b.textContent.trim() === 'Load more sessions').scrollIntoView({ block: 'center' }); return true; })()"
  );
  await browser("wait", "500");
  await click("Load more sessions");
  await text("Roster fixture 46");
  const more = requests.find((url) => url.searchParams.get("cursor") === "session-page-2");
  assert.equal(more?.searchParams.get("generation"), generation);
  assert.equal(await evaluate("window.scrollY > 0"), true, "The roster scrolls the page");
  await browser("scroll", "up", "10000");
  await click("Tree scope");
  await text("3 observed sessions");
  assert.equal(await evaluate('new URLSearchParams(location.search).get("related")'), "TEST-2");
  await browser("set", "viewport", "390", "844");
  await browser("open", `${origin}/fleet?project=TEST&${base}`);
  await text(stale.title);
  assert.equal(
    await evaluate("document.documentElement.scrollWidth === innerWidth"),
    true,
    "No phone horizontal scroll"
  );
  await click(open);
  await text(branch.title);
  await text("No price recorded");
  await text("0 of 4 sessions priced");
  await text("1 session not read yet");
  assert.equal(
    await evaluate("document.documentElement.scrollWidth === innerWidth"),
    true,
    "The launch tree also fits the phone"
  );
  if (evidence) await browser("screenshot", join(evidence, "fleet-phone.png"));
  await click("All fleet");
  await text("50 observed sessions");
  await click("Project scope");
  await text("3 observed sessions");
  assert.equal(await evaluate('new URLSearchParams(location.search).get("project")'), "TEST");
  await browser("open", `${origin}/fleet?root=TEST-999&${base}`);
  await text("No live sessions observed in this scope");
  assert.equal(await evaluate(`${table} === null`), true, "An empty scope does not mount a roster");
  console.log(
    "Fleet browser: roster evidence, scope, native scrolling, tree paging and cached opens passed at both widths."
  );
} catch (error) {
  console.error(error);
  throw error;
} finally {
  try {
    if (browserOpened) await browser("close");
  } finally {
    await server.close();
  }
}
