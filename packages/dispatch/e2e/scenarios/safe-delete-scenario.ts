import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { runDispatchCli } from "@legion/envoy-client/dispatch-cli";
import { Y } from "@legion/proof-editor/sync-wire";
import { type Browser, expect, type Page } from "@playwright/test";
import { devSignInPath, sessionCookieFrom } from "../api";
import { openBearerContext } from "../bearer-browser";
import { documentFrame } from "../document-frames";
import { connectedDot, documentEditor } from "../editor";
import { keptEditsPanel, storedRows } from "../kept-edits";
import { type RawSocketEvidence, rawDocumentSocket } from "../tools/raw-document-socket";

const controls = [
  "none",
  "delete_count_fence_off",
  "capability_check_off",
  "generation_check_off",
] as const;
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/u;
const limit = 15_000;
const seed = "Starting paragraph for the delete check.";

export class ScenarioSetupError extends Error {}

type Control = (typeof controls)[number];
type Mode = "deployment" | "test";
type Release = { tag: string; digest: string };
type Kubernetes = {
  context: string;
  namespace: string;
  deployment: string;
  selector: string;
  container: string;
};
type Inputs = { origin: string; project: string; control: Control; directory: string } & (
  | { mode: "test"; login: string }
  | {
      mode: "deployment";
      bearer: string;
      session: string;
      releases: { s1: Release; s2: Release };
      kube: Kubernetes;
    }
);

type HttpAnswer<T> = { status: number; code?: string; body?: T };
type LiveText = {
  markdown: string;
  unsettled: boolean;
  delete_count: number;
  document_delete: boolean;
};
type VersionText = { markdown: string };
type Check = { name: string; passed: boolean; observed: string };
type Texts = { A: string; B: string; C: string; D: string; E: string };
type Target = { artifactId: string; issueKey: string; slug: string; name: string; address: string };
type DocumentEvidence = {
  path: "page" | "cli";
  artifactId: string;
  issueKey: string;
  texts: Texts;
  checks: Check[];
  rawSocket: RawSocketEvidence;
  storage: "PENDING";
};
type Site = { inputs: Inputs; bearer: string; session: string; runId: string };

export function checkInputs(env: NodeJS.ProcessEnv): Inputs {
  const take = (name: string, pattern: RegExp): string => {
    const value = env[name];
    if (value === undefined || !pattern.test(value))
      throw new ScenarioSetupError(`${name} is missing or invalid`);
    return value;
  };
  const mode = (env.DISPATCH_CHECK_MODE ?? "deployment") as Mode;
  const control = (env.DISPATCH_CHECK_CONTROL ?? "none") as Control;
  if (
    (mode !== "test" && mode !== "deployment") ||
    !controls.includes(control) ||
    (mode === "deployment" && control !== "none")
  ) {
    throw new ScenarioSetupError("Invalid scenario mode or control");
  }
  const url = URL.parse(env.DISPATCH_URL ?? "");
  if (
    url === null ||
    url.username !== "" ||
    url.password !== "" ||
    url.pathname !== "/" ||
    url.search !== "" ||
    url.hash !== ""
  ) {
    throw new ScenarioSetupError(
      "DISPATCH_URL must name an origin with no credentials, path or parameters"
    );
  }
  const project = take("DISPATCH_CHECK_PROJECT", /^[A-Z][A-Z0-9_]*$/u);
  const common = { origin: url.origin, project, control, directory: env.DISPATCH_CHECK_DIR ?? "" };
  if (mode === "test") {
    if (
      url.protocol !== "http:" ||
      url.hostname !== "127.0.0.1" ||
      url.port === "" ||
      url.port !== env.DISPATCH_E2E_PORT ||
      env.DISPATCH_E2E_REUSE_SERVERS !== "1"
    ) {
      throw new ScenarioSetupError(
        "Test mode requires the private loopback with-harness.sh server"
      );
    }
    return { ...common, mode, login: env.DEV_SIGNIN_LOGIN ?? "alice" };
  }
  if (url.protocol !== "https:") throw new ScenarioSetupError("Deployment mode requires HTTPS");
  const release = (label: "S1" | "S2"): Release => ({
    tag: take(`DISPATCH_CHECK_${label}_TAG`, /^[a-zA-Z0-9][a-zA-Z0-9._-]*$/u),
    digest: take(`DISPATCH_CHECK_${label}_DIGEST`, /^sha256:[0-9a-f]{64}$/u),
  });
  const name = /^[a-z0-9][a-z0-9.-]*$/u;
  return {
    ...common,
    mode,
    bearer: take("DISPATCH_CHECK_BEARER", /^dsp_[a-zA-Z0-9_-]+$/u),
    session: take("DISPATCH_SESSION_ID", /^[a-zA-Z0-9][a-zA-Z0-9._:-]*$/u),
    releases: { s1: release("S1"), s2: release("S2") },
    kube: {
      context: take("DISPATCH_CHECK_KUBE_CONTEXT", /^[a-zA-Z0-9][a-zA-Z0-9._:@/-]*$/u),
      namespace: take("DISPATCH_CHECK_KUBE_NAMESPACE", name),
      deployment: take("DISPATCH_CHECK_KUBE_DEPLOYMENT", name),
      selector: take("DISPATCH_CHECK_KUBE_SELECTOR", /^[a-zA-Z0-9][a-zA-Z0-9._/=,()! -]*$/u),
      container: take("DISPATCH_CHECK_KUBE_CONTAINER", name),
    },
  };
}

function responseCode(body: { code?: unknown } | undefined): string | undefined {
  const code = body?.code;
  return typeof code === "string" && /^[A-Z][A-Z0-9_]{0,79}$/u.test(code) ? code : undefined;
}

async function http<T>(
  origin: string,
  path: string,
  init: RequestInit = {}
): Promise<HttpAnswer<T>> {
  try {
    const url = new URL(path, origin);
    if (url.origin !== origin) return { status: 0 };
    const response = await fetch(url, {
      ...init,
      redirect: "manual",
      signal: AbortSignal.timeout(limit),
    });
    const body = (await response.json().catch(() => undefined)) as
      | (T & { code?: unknown })
      | undefined;
    return { status: response.status, code: responseCode(body), body };
  } catch {
    return { status: 0 };
  }
}

function answerLine(answer: { status: number; code?: string }): string {
  return answer.status === 0
    ? "no response"
    : `HTTP ${answer.status}${answer.code === undefined ? "" : ` ${answer.code}`}`;
}

export async function checkDeployment(inputs: Inputs) {
  type FleetPod = { pod: string; commit: string; document_delete: string | null };
  type Health = {
    commit?: string;
    fleet_commit?: string;
    fleet_pods?: FleetPod[];
    document_delete?: string;
  };
  const answer = await http<Health>(inputs.origin, "/healthz");
  if (answer.status !== 200 || answer.body?.document_delete !== `project:${inputs.project}`) {
    throw new ScenarioSetupError(
      "/healthz does not report the delete flag enabled only for the selected project"
    );
  }
  const hash = (value: string | undefined) =>
    /^[0-9a-f]{7,40}$/u.test(value ?? "") ? value : null;
  const health = {
    commit: hash(answer.body.commit) ?? null,
    fleet_commit: hash(answer.body.fleet_commit) ?? null,
    fleet_pods: Array.isArray(answer.body.fleet_pods)
      ? answer.body.fleet_pods.map((entry) => ({
          pod: /^[a-z0-9][a-z0-9.-]*$/u.test(entry?.pod ?? "") ? entry.pod : null,
          commit: hash(entry?.commit) ?? null,
          document_delete:
            entry?.document_delete === `project:${inputs.project}` ? entry.document_delete : null,
        }))
      : null,
  };
  if (inputs.mode === "test") return { health };
  if (health.commit === null || health.fleet_pods === null || health.fleet_pods.length === 0) {
    throw new ScenarioSetupError("/healthz did not report a deployment commit and live pod roster");
  }
  const { kube, releases } = inputs;
  const command = ["--context", kube.context, "--namespace", kube.namespace, "get"];
  const env = { ...process.env };
  delete env.DISPATCH_CHECK_BEARER;
  const kubectl = <T>(args: string[]): T => {
    try {
      return JSON.parse(
        execFileSync("kubectl", [...command, ...args, "-o", "json"], {
          encoding: "utf8",
          env,
          stdio: ["ignore", "pipe", "pipe"],
          timeout: limit,
        })
      ) as T;
    } catch {
      throw new ScenarioSetupError("kubectl could not read the selected deployment or pods");
    }
  };
  const deployment = kubectl<{ spec: { replicas: number } }>(["deployment", kube.deployment]);
  type Pod = {
    metadata: { name: string; deletionTimestamp?: string };
    status?: {
      phase?: string;
      containerStatuses?: { name: string; imageID: string; ready: boolean }[];
    };
  };
  const { items } = kubectl<{ items: Pod[] }>(["pods", "-l", kube.selector]);
  const replicas = deployment.spec.replicas;
  const pods = items
    .filter((pod) => pod.metadata.deletionTimestamp === undefined)
    .map((pod) => {
      const container = pod.status?.containerStatuses?.find(({ name }) => name === kube.container);
      const digest = /(?:^|@)(sha256:[0-9a-f]{64})$/u.exec(container?.imageID ?? "")?.[1];
      return { name: pod.metadata.name, phase: pod.status?.phase, digest, ready: container?.ready };
    });
  if (
    !Number.isSafeInteger(replicas) ||
    replicas < 1 ||
    replicas !== pods.length ||
    pods.some(
      ({ name, phase, digest, ready }) =>
        !/^[a-z0-9][a-z0-9.-]*$/u.test(name) ||
        phase !== "Running" ||
        ready !== true ||
        digest === undefined
    )
  ) {
    throw new ScenarioSetupError(
      "The selected pods do not enumerate the ready deployment replicas and image digests"
    );
  }
  const live = new Set(health.fleet_pods.map(({ pod }) => pod));
  if (
    health.fleet_pods.length !== replicas ||
    live.size !== replicas ||
    health.fleet_pods.some(
      ({ commit, document_delete }) => commit !== health.commit || document_delete === null
    ) ||
    pods.some(({ name }) => !live.has(name))
  ) {
    throw new ScenarioSetupError(
      "/healthz pod names, commit or scratch flag disagree with the ready deployment"
    );
  }
  return { releases, kubernetes: { ...kube, replicas, pods }, health };
}

function authorized(bearer: string): Record<string, string> {
  return { Authorization: `Bearer ${bearer}` };
}

function jsonWrite(method: string, headers: Record<string, string>, body: object): RequestInit {
  return {
    method,
    headers: { ...headers, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  };
}

async function testCredential(inputs: Extract<Inputs, { mode: "test" }>, runId: string) {
  const { origin, project, login } = inputs;
  const signIn = await fetch(new URL(devSignInPath(login), origin), {
    redirect: "manual",
    signal: AbortSignal.timeout(limit),
  }).catch(() => undefined);
  const cookie = signIn?.status === 302 ? sessionCookieFrom(signIn) : undefined;
  if (cookie === undefined)
    throw new ScenarioSetupError("Private harness dev sign-in returned no session cookie");
  const headers = { Cookie: cookie, Origin: origin };
  const existing = await http<{ key: string }[]>(origin, "/api/v1/projects", { headers });
  if (existing.status !== 200 || !Array.isArray(existing.body)) {
    throw new ScenarioSetupError(`Harness project list: ${answerLine(existing)}`);
  }
  if (!existing.body.some(({ key }) => key === project)) {
    const made = await http(
      origin,
      "/api/v1/projects",
      jsonWrite("POST", headers, {
        key: project,
        name: "Document delete acceptance",
      })
    );
    if (made.status !== 201)
      throw new ScenarioSetupError(`Harness project creation: ${answerLine(made)}`);
  }
  const minted = await http<{ id: string; token: string }>(
    origin,
    "/api/v1/me/agent-tokens",
    jsonWrite("POST", headers, {
      name: `Document delete check ${runId}`,
      projects: [project],
      scopes: ["person"],
      expires_at: new Date(Date.now() + 30 * 60_000).toISOString(),
    })
  );
  if (
    minted.status !== 201 ||
    minted.body === undefined ||
    !uuid.test(minted.body.id) ||
    !/^dsp_[a-zA-Z0-9_-]+$/u.test(minted.body.token)
  ) {
    throw new ScenarioSetupError(`Harness personal token mint: ${answerLine(minted)}`);
  }
  const { id, token } = minted.body;
  return {
    bearer: token,
    async revoke() {
      return http(origin, `/api/v1/me/agent-tokens/${id}`, { method: "DELETE", headers });
    },
  };
}

function api<T>(site: Site, path: string, body?: object): Promise<HttpAnswer<T>> {
  const headers = authorized(site.bearer);
  return http<T>(
    site.inputs.origin,
    path,
    body === undefined ? { headers } : jsonWrite("POST", headers, body)
  );
}

async function prepare(site: Site, name: string): Promise<Target> {
  const actor = { kind: "session", id: site.session };
  const issue = await api<{ key: string }>(site, "/api/v1/issues", {
    project: site.inputs.project,
    title: name,
    actor,
  });
  const issueKey = issue.body?.key;
  if (
    issue.status !== 201 ||
    typeof issueKey !== "string" ||
    !issueKey.startsWith(`${site.inputs.project}-`) ||
    !/^[A-Z0-9_]+-[1-9][0-9]*$/u.test(issueKey)
  ) {
    throw new ScenarioSetupError(`New scratch issue: ${answerLine(issue)}`);
  }
  const made = await api<{ artifact: { id: string; slug: string } }>(
    site,
    `/api/v1/issues/${issueKey}/artifacts`,
    {
      name,
      actor,
      content: `${seed}\n`,
    }
  );
  const artifact = made.body?.artifact;
  if (
    made.status !== 201 ||
    artifact === undefined ||
    !uuid.test(artifact.id) ||
    !/^[a-z0-9][a-z0-9-]*$/u.test(artifact.slug)
  ) {
    throw new ScenarioSetupError(`New scratch document: ${answerLine(made)}`);
  }
  const { id, slug } = artifact;
  return {
    artifactId: id,
    issueKey,
    slug,
    name,
    address: `${site.inputs.origin}/issues/${issueKey}/artifacts/${slug}`,
  };
}

async function cli(site: Site, target: Target, command: string, flags: string[] = []) {
  const path = `/api/v1/artifacts/${target.artifactId}`;
  let answer: HttpAnswer<unknown> = { status: 0 };
  let output = "";
  const fetchImpl: typeof fetch = Object.assign(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : input);
      if (url.origin !== site.inputs.origin) throw new Error("CLI requested another origin");
      const response = await fetch(input, { ...init, redirect: "manual" });
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      const isRead = command === "doc-read" && method === "GET" && url.pathname === `${path}/text`;
      const isWrite =
        method !== "GET" && (url.pathname === path || url.pathname.startsWith(`${path}/`));
      if (isRead || isWrite) {
        const body = response.headers.get("Content-Type")?.includes("application/json")
          ? ((await response
              .clone()
              .json()
              .catch(() => undefined)) as { code?: unknown } | undefined)
          : undefined;
        answer = { status: response.status, code: responseCode(body) };
      }
      return response;
    },
    { preconnect: fetch.preconnect }
  );
  const exit = await runDispatchCli(
    [command, "--issue", target.issueKey, "--artifact", target.slug, ...flags],
    {
      DISPATCH_HOST: "omp",
      HOME: join(site.inputs.directory, "cli-home"),
      DISPATCH_STATE_DIR: join(site.inputs.directory, "cli-state"),
      DISPATCH_URL: site.inputs.origin,
      DISPATCH_TOKEN: site.bearer,
      DISPATCH_SESSION_ID: site.session,
    },
    {
      cwd: site.inputs.directory,
      readText: (path) => readFileSync(path, "utf8"),
      fetchImpl,
      nearestAncestorNamed: () => undefined,
      stdout: (text) => {
        output += text;
      },
      stderr: () => undefined,
    }
  );
  return { answer, exit, output };
}

function rawEndpoint(origin: string, id: string): URL {
  const address = new URL(`/ws/doc/${id}`, origin);
  address.protocol = address.protocol === "https:" ? "wss:" : "ws:";
  return address;
}

function earlierUpdate(marker: string): Uint8Array {
  const doc = new Y.Doc();
  try {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText(marker)]);
    doc.getXmlFragment("prosemirror").push([paragraph]);
    return Y.encodeStateAsUpdate(doc);
  } finally {
    doc.destroy();
  }
}

function textInUpdate(update: Uint8Array): string {
  return Y.decodeUpdate(update)
    .structs.flatMap((item) =>
      item instanceof Y.Item && item.content instanceof Y.ContentString ? [item.content.str] : []
    )
    .join("");
}

async function waitFor<T>(read: () => Promise<T>, accepts: (value: T) => boolean): Promise<T> {
  const until = performance.now() + limit;
  for (;;) {
    const value = await read();
    if (accepts(value) || performance.now() >= until) return value;
    await sleep(150);
  }
}

async function drive<T>(action: () => Promise<T>): Promise<T | undefined> {
  try {
    return await action();
  } catch {
    return undefined;
  }
}

function trackWrites(page: Page, id: string) {
  const receipts: { text: string; status: number }[] = [];
  const addresses: URL[] = [];
  page.on("websocket", (socket) => {
    const address = new URL(socket.url());
    if (address.pathname !== `/ws/doc/${id}`) return;
    addresses.push(address);
    const replies: string[] = [];
    socket.on("framesent", ({ payload }) => {
      const frame = documentFrame(payload, "page", 0, 0);
      if (frame.update !== undefined) replies.push(textInUpdate(frame.update));
    });
    socket.on("framereceived", ({ payload }) => {
      const status = documentFrame(payload, "server", 0, 0).status;
      if (status === undefined) return;
      const text = replies.shift();
      if (text !== undefined) receipts.push({ text, status });
    });
  });
  return {
    addresses,
    receipt(marker: string): boolean {
      return receipts.some(({ text, status }) => status === 1 && text.includes(marker));
    },
  };
}

async function typeMarker(page: Page, marker: string): Promise<void> {
  const editor = documentEditor(page);
  await editor.press("Control+End");
  await editor.press("Enter");
  await page.keyboard.insertText(marker);
}

async function openEditor(page: Page, address: string, marker: string): Promise<void> {
  await page.goto(address, { waitUntil: "domcontentloaded" });
  await expect(documentEditor(page)).toContainText(marker);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
}

async function isolateSecondPage(page: Page, origin: string, id: string) {
  let isolated = false;
  await page.route(
    (url) => url.origin === origin,
    (route) => (isolated ? route.abort("internetdisconnected") : route.continue())
  );
  await page.addInitScript((artifactId) => {
    let offline = false;
    const Native = window.WebSocket;
    const deferredClose: (() => void)[] = [];
    const closed: number[] = [];
    const isDocument = (url: string) =>
      new URL(url, location.href).pathname === `/ws/doc/${artifactId}`;
    window.addEventListener("dispatch-check-offline", () => {
      offline = true;
    });
    window.addEventListener("dispatch-check-online", () => {
      offline = false;
      for (const deliver of deferredClose.splice(0)) deliver();
    });
    window.addEventListener("dispatch-check-close-codes", (event) => {
      (event as CustomEvent<(codes: number[]) => void>).detail(closed.slice());
    });
    window.WebSocket = class extends Native {
      constructor(url: string | URL, protocols?: string | string[]) {
        super(url, protocols);
        this.addEventListener("message", (event) => {
          if (offline) event.stopImmediatePropagation();
        });
        if (isDocument(String(url)))
          this.addEventListener("close", (event) => {
            if (!event.isTrusted) return;
            closed.push(event.code);
            if (!offline) return;
            event.stopImmediatePropagation();
            deferredClose.push(() => this.dispatchEvent(event));
          });
      }
      override send(data: Parameters<WebSocket["send"]>[0]): void {
        if (!offline) super.send(data);
      }
    };
  }, id);
  return {
    async offline(): Promise<void> {
      isolated = true;
      await page.evaluate(() => window.dispatchEvent(new Event("dispatch-check-offline")));
    },
    async online(): Promise<void> {
      isolated = false;
      await page.evaluate(() => window.dispatchEvent(new Event("dispatch-check-online")));
    },
    closes: () =>
      page.evaluate(() => {
        let closed: number[] = [];
        window.dispatchEvent(
          new CustomEvent("dispatch-check-close-codes", {
            detail: (codes: number[]) => {
              closed = codes;
            },
          })
        );
        return closed;
      }),
  };
}

async function newest(site: Site, path: string) {
  const head = await api<{ versions?: { number: number }[] }>(site, path);
  const versions = head.body?.versions;
  const version = Array.isArray(versions)
    ? Math.max(0, ...versions.map(({ number }) => number))
    : 0;
  if (head.status !== 200 || !Number.isSafeInteger(version) || version < 1) {
    return { status: head.status, version: 0, body: undefined };
  }
  return { version, ...(await api<VersionText>(site, `${path}/versions/${version}`)) };
}

function markerLine(markdown: string | undefined, texts: Texts): string {
  if (typeof markdown !== "string") return "no Markdown";
  const found = Object.entries(texts)
    .filter(([, text]) => markdown.includes(text))
    .map(([key]) => key);
  return `markers: ${found.join(", ") || "none"}`;
}

async function clickWrite(
  page: Page,
  action: () => Promise<void>,
  method: string,
  path: string
): Promise<HttpAnswer<unknown>> {
  const pending = page
    .waitForResponse(
      (response) =>
        response.request().method() === method && new URL(response.url()).pathname === path,
      { timeout: limit }
    )
    .catch(() => undefined);
  await drive(action);
  const response = await pending;
  const body = (await response?.json().catch(() => undefined)) as { code?: unknown } | undefined;
  return { status: response?.status() ?? 0, code: responseCode(body) };
}

async function runSurface(
  browser: Browser,
  site: Site,
  path: "page" | "cli"
): Promise<DocumentEvidence> {
  const name = `Delete check ${path} ${site.runId}`;
  const target = await prepare(site, name);
  const { artifactId, issueKey, address } = target;
  const route = `/api/v1/artifacts/${artifactId}`;
  const textRoute = `${route}/text`;
  const texts = {
    A: `A-${artifactId}`,
    B: `B-${artifactId}`,
    C: `C-${artifactId}`,
    D: `D-${artifactId}`,
    E: `E-${artifactId}`,
  };
  const checks: Check[] = [];
  const mark = (name: string, passed: boolean, observed: string) =>
    checks.push({ name, passed, observed });
  const reading = () => api<LiveText>(site, textRoute);
  const original = await reading();
  if (
    original.status !== 200 ||
    original.body?.delete_count !== 0 ||
    original.body.document_delete !== true
  ) {
    throw new ScenarioSetupError(
      `${path}: scratch document is not live with count 0 and delete enabled`
    );
  }

  const writer = await openBearerContext(browser, {
    origin: site.inputs.origin,
    bearer: site.bearer,
  });
  try {
    const returning = await openBearerContext(browser, {
      origin: site.inputs.origin,
      bearer: site.bearer,
    });
    try {
      const first = await writer.newPage();
      const second = await returning.newPage();
      const opened = trackWrites(first, artifactId);
      const secondOpened = trackWrites(second, artifactId);
      const isolation = await isolateSecondPage(second, site.inputs.origin, artifactId);
      const ready = await drive(async () => {
        await Promise.all([openEditor(first, address, seed), openEditor(second, address, seed)]);
        return true;
      });
      if (
        ready !== true ||
        (await writer.cookies()).length !== 0 ||
        (await returning.cookies()).length !== 0
      ) {
        throw new ScenarioSetupError(
          `${path}: two writable cookie-free document pages were not ready`
        );
      }
      const initialSocket = secondOpened.addresses.find(
        (url) =>
          url.searchParams.get("delete_count") === "0" &&
          url.searchParams.get("web_capabilities")?.split(",").includes("document-delete")
      );
      if (initialSocket === undefined)
        throw new ScenarioSetupError(`${path}: second page opened no capable count-0 socket`);

      const aTyped = await drive(() => typeMarker(first, texts.A).then(() => true));
      const beforeDelete = await waitFor(
        reading,
        (value) =>
          aTyped !== true ||
          (opened.receipt(texts.A) && value.body?.markdown?.includes(texts.A) === true)
      );
      const aReceipt = opened.receipt(texts.A);
      mark(
        "A stored before delete",
        aReceipt && beforeDelete.body?.markdown?.includes(texts.A) === true,
        `matching durable receipt: ${aReceipt}; ${answerLine(beforeDelete)}; ${markerLine(beforeDelete.body?.markdown, texts)}`
      );

      const counted = drive(() => cli(site, target, "doc-read"));
      const offline = await drive(() => isolation.offline().then(() => true));
      const bTyped =
        offline === true
          ? await drive(() => typeMarker(second, texts.B).then(() => true))
          : undefined;
      const rows =
        bTyped === true
          ? ((await drive(() =>
              waitFor(
                () => storedRows(second, artifactId),
                (saved) =>
                  saved.some((row) => textInUpdate(Uint8Array.from(row.update)).includes(texts.B))
              )
            )) ?? [])
          : [];
      const bRow = rows.find(
        (row) =>
          "deletes" in row &&
          row.deletes === 0 &&
          textInUpdate(Uint8Array.from(row.update)).includes(texts.B)
      );
      const bUpdates =
        bRow === undefined
          ? []
          : rows
              .filter(
                (row) =>
                  row.clientId === bRow.clientId &&
                  row.seq <= bRow.seq &&
                  "deletes" in row &&
                  row.deletes === 0
              )
              .map(({ update }) => Uint8Array.from(update));
      const beforeDeleteText = await reading();
      const bAbsent =
        typeof beforeDeleteText.body?.markdown === "string" &&
        !beforeDeleteText.body.markdown.includes(texts.B);
      mark(
        "B saved offline at count 0",
        bRow !== undefined && bAbsent,
        `send isolation: ${offline === true}; saved rows: ${rows.length}; marker row stamped 0: ${bRow !== undefined}; absent from server text: ${bAbsent}`
      );
      const notes = await counted;
      const deleteCount = /^Delete count: (\d+)$/mu.exec(notes?.output ?? "")?.[1];
      mark(
        "CLI read at count 0",
        notes?.exit === 0 && notes.answer.status === 200 && deleteCount === "0",
        `exit ${notes?.exit ?? "unknown"}; ${answerLine(notes?.answer ?? { status: 0 })}; delete count ${deleteCount ?? "missing"}`
      );

      const preVersion = await newest(site, route);
      mark(
        "A not in newest version before delete",
        preVersion.status === 200 &&
          typeof preVersion.body?.markdown === "string" &&
          !preVersion.body.markdown.includes(texts.A),
        `version ${preVersion.version}; ${answerLine(preVersion)}; ${markerLine(preVersion.body?.markdown, texts)}`
      );

      const lifecycle = async (action: "delete" | "restore", click: () => Promise<void>) => {
        const isDelete = action === "delete";
        const result =
          path === "cli" ? await drive(() => cli(site, target, `artifact-${action}`)) : undefined;
        const answered =
          path === "page"
            ? await clickWrite(
                first,
                click,
                isDelete ? "DELETE" : "POST",
                isDelete ? route : `${route}/restores`
              )
            : (result?.answer ?? { status: 0 });
        const accepted =
          answered.status >= 200 &&
          answered.status < 300 &&
          (path === "page" || result?.exit === 0);
        mark(
          `${action} surface accepted`,
          accepted,
          path === "page"
            ? answerLine(answered)
            : `${answerLine(answered)}; CLI exit ${result?.exit ?? "unknown"}`
        );
      };
      await lifecycle("delete", async () => {
        await first
          .getByTestId("artifact-header")
          .getByRole("button", { name: "Delete", exact: true })
          .click();
        await first
          .getByRole("dialog", { name: `Delete ${name}?` })
          .getByRole("button", { name: "Delete", exact: true })
          .click();
      });
      const gone = await reading();
      mark(
        "deleted text read is 410",
        gone.status === 410 && gone.code === "ARTIFACT_DELETED",
        answerLine(gone)
      );

      await lifecycle("restore", async () => {
        await first.goto(address, { waitUntil: "domcontentloaded" });
        await first
          .getByTestId("deleted-document")
          .getByRole("button", { name: "Restore", exact: true })
          .click();
      });
      const restoredText = await reading();
      mark(
        "restored count is 1",
        restoredText.status === 200 && restoredText.body?.delete_count === 1,
        `${answerLine(restoredText)}; count ${Number.isSafeInteger(restoredText.body?.delete_count) ? restoredText.body?.delete_count : "missing"}`
      );
      mark(
        "restore returned A before C",
        restoredText.body?.markdown?.includes(texts.A) === true,
        markerLine(restoredText.body?.markdown, texts)
      );

      const cReceipt = await drive(async () => {
        const after = await writer.newPage();
        try {
          const written = trackWrites(after, artifactId);
          await openEditor(after, address, seed);
          await typeMarker(after, texts.C);
          return await waitFor(async () => written.receipt(texts.C), Boolean);
        } finally {
          await after.close();
        }
      });
      mark(
        "C stored after restore",
        cReceipt === true,
        `matching durable receipt: ${cReceipt === true}`
      );

      await drive(() => isolation.online());
      const closes =
        (await drive(() => waitFor(isolation.closes, (codes) => codes.length > 0))) ?? [];
      mark(
        "second page socket closes with 4410",
        closes.includes(4410),
        `close codes: ${closes.join(", ") || "none"}`
      );
      const kept = await drive(async () => {
        await second.goto(`${site.inputs.origin}/unsent-edits/${artifactId}`, {
          waitUntil: "domcontentloaded",
        });
        await expect(
          keptEditsPanel(second).getByTestId("kept-edit").filter({ hasText: texts.B })
        ).toBeVisible();
        return true;
      });
      mark(
        "B is kept",
        kept === true,
        kept === true ? "the unsent edits panel shows B" : "B not visible in the unsent edits panel"
      );

      const missingSocket: RawSocketEvidence = { status: 0, sent: false };
      const bSocket =
        bUpdates.length === 0
          ? missingSocket
          : ((await drive(() =>
              rawDocumentSocket(
                site.inputs.origin,
                site.bearer,
                initialSocket,
                artifactId,
                Y.mergeUpdates(bUpdates)
              )
            )) ?? missingSocket);
      mark(
        "saved B replay refused at count 0",
        bSocket.closeCode === 4410 && !bSocket.sent,
        `${answerLine(bSocket)}; scope ${bSocket.scope ?? "none"}; sent ${bSocket.sent}; close ${bSocket.closeCode ?? "none"}; receipt ${bSocket.receipt ?? "none"}`
      );
      const earlier = rawEndpoint(site.inputs.origin, artifactId);
      earlier.searchParams.set("schema_version", "22");
      earlier.searchParams.set("schema_creatable", "18");
      const rawSocket =
        (await drive(() =>
          rawDocumentSocket(
            site.inputs.origin,
            site.bearer,
            earlier,
            artifactId,
            earlierUpdate(texts.D)
          )
        )) ?? missingSocket;
      mark(
        "raw socket gets 409 EARLIER_PAGE_REFUSED",
        rawSocket.status === 409 && rawSocket.code === "EARLIER_PAGE_REFUSED" && !rawSocket.sent,
        `${answerLine(rawSocket)}; scope ${rawSocket.scope ?? "none"}; sent ${rawSocket.sent}; receipt ${rawSocket.receipt ?? "none"}`
      );

      const stale =
        deleteCount !== "0"
          ? undefined
          : await drive(() =>
              cli(site, target, "doc-edit", [
                "--delete-count",
                deleteCount,
                "--ops-json",
                JSON.stringify([{ op: "replace", find: seed, with: `${seed}\n\n${texts.E}` }]),
              ])
            );
      mark(
        "CLI edit gets 409 DOCUMENT_DELETED_SINCE_READ",
        stale !== undefined &&
          stale.exit !== 0 &&
          stale.answer.status === 409 &&
          stale.answer.code === "DOCUMENT_DELETED_SINCE_READ" &&
          /(?:^|\n)DOCUMENT_DELETED_SINCE_READ:/u.test(stale.output),
        `exit ${stale?.exit ?? "unknown"}; ${answerLine(stale?.answer ?? { status: 0 })}`
      );

      const settled = await waitFor(
        reading,
        ({ body }) =>
          body?.unsettled === false &&
          typeof body.markdown === "string" &&
          body.markdown.includes(texts.C)
      );
      const latest = await newest(site, route);
      const onlyAC = (value: string | undefined) =>
        typeof value === "string" &&
        value.includes(texts.A) &&
        value.includes(texts.C) &&
        ![texts.B, texts.D, texts.E].some((text) => value.includes(text));
      mark(
        "settled text has A and C only",
        settled.status === 200 &&
          settled.body?.unsettled === false &&
          onlyAC(settled.body.markdown),
        `${answerLine(settled)}; unsettled: ${typeof settled.body?.unsettled === "boolean" ? settled.body.unsettled : "unknown"}; ${markerLine(settled.body?.markdown, texts)}`
      );
      mark(
        "newest version has A and C only",
        latest.status === 200 && onlyAC(latest.body?.markdown),
        `version ${latest.version}; ${answerLine(latest)}; ${markerLine(latest.body?.markdown, texts)}`
      );
      return { path, artifactId, issueKey, texts, checks, rawSocket, storage: "PENDING" };
    } finally {
      await returning.close();
    }
  } finally {
    await writer.close();
  }
}

export async function runSafeDeleteScenario(
  browser: Browser,
  inputs: Inputs,
  runId: string
): Promise<DocumentEvidence[]> {
  const minted = inputs.mode === "test" ? await testCredential(inputs, runId) : undefined;
  const bearer = inputs.mode === "deployment" ? inputs.bearer : minted?.bearer;
  if (bearer === undefined) throw new ScenarioSetupError("Scenario has no personal bearer");
  const session = inputs.mode === "deployment" ? inputs.session : `safe-delete-${runId}`;
  const site = { inputs, bearer, runId, session };
  const documents: DocumentEvidence[] = [];
  try {
    const who = await api<{ kind: string; owner: string; scopes: string[] }>(
      site,
      "/api/v1/whoami"
    );
    if (
      who.status !== 200 ||
      who.body?.kind !== "agent" ||
      !who.body.owner ||
      !who.body.scopes?.includes("person") ||
      who.body.scopes.includes("read")
    ) {
      throw new ScenarioSetupError(
        `A writable personal bearer with person scope is required: ${answerLine(who)}`
      );
    }
    documents.push(await runSurface(browser, site, "page"));
    documents.push(await runSurface(browser, site, "cli"));
  } finally {
    if (minted !== undefined) {
      const answer = await minted.revoke();
      for (const document of documents)
        document.checks.push({
          name: "harness personal bearer revoked",
          passed: answer.status === 204,
          observed: answerLine(answer),
        });
    }
  }
  return documents;
}
