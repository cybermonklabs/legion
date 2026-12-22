/** What the rows of `e2e/creation-hold-daemons.multiprocess.e2e.ts` share: case 8 of the check
 *  c-rolling-deploy, the creation hold's daemon term, on two processes of this build.
 *
 *  Each row starts both processes with a declaration period of 60 s and a one-second registry
 *  heartbeat (`startProcess`'s `declarationPeriod` and `processHeartbeat`), so a declaration lapses
 *  after 120 s and a re-check pass runs every 3 s; the reset before the next row puts the run's own
 *  pair back. It makes the document project `HOLD`, the daemons' projects `D1`, private with alice
 *  alone on its access list, and `D2`, public, and names the daemons in `legion_settings` through
 *  the setting's own route.
 *
 *  A daemon (`LegionDaemon`) makes its requests with its own broker token, which
 *  `e2e/fake-broker.ts` calls live, presented under DPoP with a proof of its own key, as a daemon's
 *  `dispatch_token_broker` presents it: the session `legion-daemon:<P>`, the one project P and the
 *  scope `legion-status`, which is what Dispatch accepts as P's daemon (`callerIsProjectDaemon`).
 *  The harness renews each daemon once a period from its first declaration on, and a row pauses a
 *  daemon's renewals where a step says otherwise.
 *
 *  A test client (`TestClient`) is a document socket opened from Node that presents this release's
 *  schema version and the creatable version a head page presents, the previous release's, so a
 *  process admits it writable and the frames it builds reach the room's apply check.
 *
 *  The two log lines the rows judge, a declaration's change and a document's first widened
 *  content, are JSON objects on each process's stderr, read from the copy the harness keeps
 *  (`processLogLines`) by their `schema`. */

import { randomUUID } from "node:crypto";

import { DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE } from "@legion/contracts";
import {
  type CreationHoldDaemon,
  type CreationHoldShown,
  DOCUMENT_CREATION_MESSAGE_PREFIX,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
  GATE_BLOCKS_FROM_DISPATCH_CONTRACT,
} from "@legion/contracts/dispatch-api-limits";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import type { Browser, BrowserContext, Locator, Page } from "@playwright/test";
import { writeVarString, writeVarUint, writeVarUint8Array } from "lib0/encoding";

import type { BlockSchema } from "../web/src/api/types";
import { schemaCreatable } from "../web/src/features/doc/schema-creatable";
import {
  baseUrl,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  e2eAgentToken,
  listIssueArtifacts,
  listIssues,
  userHeaders,
} from "./api";
import {
  admittedSocket,
  changeOf,
  pinContext,
  routedPage,
  statelessOn,
  storedMarkdown,
} from "./document-checks";
import { type DocumentFrame, documentFrame } from "./document-frames";
import { type DocumentTransport, documentEditor, openSpec, placeCaret } from "./editor";
import { fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { processLogLines, startProcess } from "./process-control";
import { processRequest } from "./process-hooks";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect } from "./test";
import { signIn } from "./users";
import { frameOf, manifestOf } from "./witness/room-probe";

/** N: the contract a named daemon must declare for creation to be allowed. */
export const N = GATE_BLOCKS_FROM_DISPATCH_CONTRACT;

/** The declaration period each row runs its processes on, as `startProcess` takes it and in
 *  milliseconds: a declaration no request renewed for two of them has lapsed. */
const DECLARATION_PERIOD = "60s";
export const PERIOD_MS = 60_000;

/** The project of every document a row writes. */
export const DOC_PROJECT = "HOLD";

/** The daemons' projects: D1's is private and lists alice alone, so bob, the second person,
 *  cannot see it; D2's and D3's are public. */
export const D1 = "D1";
export const D2 = "D2";
export const D3 = "D3";

/** The paragraph of the seed's requirement, of its check and of its decision. */
export const REQUIRED = "The reply names the hold.";
export const CHECKED = "The check reads the reply.";

/** A document that holds no widened content: a requirement and a check, which hold paragraphs
 *  alone, and a decision, which holds any block, so a list inside it is no widened content. */
export const SEED = [
  "Earlier.",
  `:::requirement{#r1}\n${REQUIRED}\n:::`,
  `:::check{#c1}\n${CHECKED}\n:::`,
  "::::decision{#d1}\nWe chose Friday.\n::::",
].join("\n\n");

/** The seed with a list inside its requirement: a document that holds widened content. */
export const LISTED_SEED = SEED.replace(
  `${REQUIRED}\n:::`,
  `${REQUIRED}\n\n- Listed in the requirement.\n:::`
);

/** A document of an issue other than its spec, which holds no widened content, and the same with
 *  a list inside its requirement. */
const NOTES = `:::requirement{#r1}\n${REQUIRED}\n:::\n`;
const LISTED_NOTES = `:::requirement{#r1}\n${REQUIRED}\n\n- Listed in the notes.\n:::\n`;

/** One holding daemon as a caller that sees its project is shown it, for each cause. */
export function none(project: string): CreationHoldDaemon {
  return { cause: "none", project };
}
export function below(project: string, declared: number): CreationHoldDaemon {
  return { cause: "below", declared, project };
}
export function lapsed(project: string): CreationHoldDaemon {
  return { cause: "lapsed", project };
}

/** The hold `daemons` hold creation by, as a caller is shown it, with no live process of the
 *  release before: `hidden` where a daemon of a project the caller cannot see holds it too. */
export function held(
  daemons: readonly CreationHoldDaemon[],
  hidden = false
): Extract<CreationHoldShown, { state: "held" }> {
  return { daemons, hidden, roll: false, state: "held" };
}

/** Starts both processes of the stack again on the rows' declaration period and heartbeat. */
async function startCase8Processes(): Promise<void> {
  for (const target of ["a", "b"] as const) {
    await startProcess(target, {
      declarationPeriod: DECLARATION_PERIOD,
      processHeartbeat: "1s",
    });
  }
}

/** The document project and the daemons' projects, D1's made private with alice on its access
 *  list (`internal/dispatch/access`: a full member sees a private project as its owner, on its
 *  list, or in a group its list names). D1 keeps the owner it was created with, since the store
 *  refuses a write that clears a project's owner; bob is neither its owner nor on its list, so he
 *  cannot see it. */
async function makeProjects(): Promise<void> {
  await createProject({ key: DOC_PROJECT, name: "Held lists" });
  for (const key of [D1, D2, D3]) await createProject({ key, name: `Daemon ${key}` });
  await sql(
    `update projects set visibility = 'private' where key = ${sqlLiteral(D1)}`,
    `insert into project_access (project_key, principal_kind, principal, added_by)
       values (${sqlLiteral(D1)}, 'person', 'alice', '{"kind":"user","id":"alice"}')`
  );
}

/** One answer of Dispatch, whatever its status: its status, its body as JSON (empty where it is
 *  none) and its text. */
export interface Answer {
  readonly status: number;
  readonly body: Readonly<Record<string, unknown>>;
  readonly text: string;
}

/** Who a request acts as: a person by the session cookie of their dev sign-in, or the shared
 *  token, which acts for no person and names its session in its body. */
export type Caller = "alice" | "bob" | "shared";

/** The session the shared token's writes name where a row names none. */
const SHARED_ACTOR = { id: "e2e-seed", kind: "session" } as const;

/** Sends `method path` as `caller`, through the proxy or pinned to `process`, and answers what
 *  Dispatch said, a refusal included. */
export async function answer(
  method: string,
  path: string,
  {
    body,
    caller = "alice",
    headers = {},
    process,
  }: {
    body?: object;
    caller?: Caller;
    headers?: Readonly<Record<string, string>>;
    process?: DispatchProcess;
  } = {}
): Promise<Answer> {
  const sent: Record<string, string> = {
    "Content-Type": "application/json",
    ...(caller === "shared"
      ? { Authorization: `Bearer ${e2eAgentToken}` }
      : await userHeaders(caller)),
    ...(process === undefined ? {} : pinnedTo(process)),
    ...headers,
  };
  const payload =
    caller === "shared" && body !== undefined && !("actor" in body)
      ? { ...body, actor: SHARED_ACTOR }
      : body;
  const response = await fetch(new URL(path, baseUrl), {
    body: payload === undefined ? undefined : JSON.stringify(payload),
    headers: sent,
    method,
  });
  const text = await response.text();
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    parsed = undefined;
  }
  return {
    body: typeof parsed === "object" && parsed !== null ? (parsed as Record<string, unknown>) : {},
    status: response.status,
    text,
  };
}

/** The hold a write's 409 CREATION_HELD carries, failing on any other answer. */
export function heldIn(answered: Answer, what: string): unknown {
  expect(answered.status, `${what}: ${answered.text}`).toBe(409);
  expect(answered.body.code, `${what}: ${answered.text}`).toBe("CREATION_HELD");
  return answered.body.held;
}

/** The hold's read route, `GET /api/v2/block-schema/creation`, as `caller` is shown it. */
export async function creationRead(caller: Caller, process?: DispatchProcess): Promise<Answer> {
  const read = await answer("GET", "/api/v2/block-schema/creation", { caller, process });
  expect(read.status, `the hold's read route as ${caller}: ${read.text}`).toBe(200);
  return read;
}

/** An edit through the edits route that puts `markdown` inside the block `block` of document
 *  `id`, as `caller`. */
export function editInto(
  id: string,
  block: string,
  markdown: string,
  caller: Caller = "alice",
  process?: DispatchProcess
): Promise<Answer> {
  return answer("POST", `/api/v1/artifacts/${id}/edits`, {
    body: { ops: [{ into: `block:${block}`, markdown, op: "insert" }] },
    caller,
    process,
  });
}

/** Names `project`'s Legion daemon in `legion_settings`, through the setting's route. Its URL is
 *  a loopback port nothing serves: no row reads a daemon's state. */
export async function nameDaemon(project: string): Promise<void> {
  const named = await answer("PUT", `/api/v2/projects/${project}/legion/daemon`, {
    body: { state_url: "http://127.0.0.1:9" },
  });
  expect(named.status, `name ${project}'s daemon: ${named.text}`).toBe(200);
}

/** Removes `project`'s row from `legion_settings`, through the setting's route. */
export async function unnameDaemon(project: string): Promise<void> {
  const removed = await answer("DELETE", `/api/v2/projects/${project}/legion/daemon`);
  expect(removed.status, `remove ${project}'s daemon: ${removed.text}`).toBe(204);
}

/** The contract `project`'s daemon's stored declaration holds: a number, `none` for a request
 *  with no header, or `no record`. */
export async function storedDeclaration(project: string): Promise<string> {
  return await sql(
    `select coalesce((select coalesce(contract::text, 'none') from legion_daemon_declarations
       where project = ${sqlLiteral(project)}), 'no record')`
  );
}

/** The read floor document `id` stored, or `none`. */
export async function floorOf(id: string): Promise<string> {
  return await sql(
    `select coalesce((select read_version::text from document_read_floors
       where artifact_id = ${sqlLiteral(id)}), 'none')`
  );
}

/** A Legion daemon of one project: its own broker token, bound to a P-256 key of its own, with
 *  which each of its requests is its boot whoami (`GET /api/v1/whoami`), declaring a contract in
 *  `Legion-Daemon-Contract` or carrying no header. The key and each request's proof are made with
 *  the platform's WebCrypto, as e2e/acceptance/broker-session.ts makes them: Playwright loads this
 *  module under Node, which `@legion/cipher-client/dpop`'s exports, a Bun build alone, do not reach. */
export class LegionDaemon {
  /** What its latest request declared: a number, null for no header, undefined before its first. */
  declared: number | null | undefined;
  /** Whether the harness renews it once a period. */
  renewing = true;
  /** When its latest request was answered, by this process's clock. */
  answeredAt = 0;

  private constructor(
    readonly project: string,
    private readonly privateKey: CryptoKey,
    private readonly publicJwk: JsonWebKey,
    private readonly token: string
  ) {}

  /** The daemon of `project`, with the token the fake broker's trade mints for the session
   *  `legion-daemon:<project>` (`tradeAnswer`, e2e/fake-broker.ts). */
  static async of(project: string): Promise<LegionDaemon> {
    const { privateKey, publicKey } = await crypto.subtle.generateKey(
      { name: "ECDSA", namedCurve: "P-256" },
      false,
      ["sign", "verify"]
    );
    const { crv, kty, x, y } = await crypto.subtle.exportKey("jwk", publicKey);
    const publicJwk = { crv, kty, x, y };
    const token = fakeBrokerToken({
      active: true,
      client_id: "dispatch-token-exchange",
      exp: Math.floor(Date.now() / 1000) + 3600,
      jkt: await jwkThumbprint(publicJwk),
      person: "fake-broker-operator@example.com",
      project_scope: "named",
      projects: [project],
      scope: "legion-status",
      session: `legion-daemon:${project}`,
    });
    return new LegionDaemon(project, privateKey, publicJwk, token);
  }

  /** One DPoP proof for `method url` beside its token: RFC 9449 Section 4.2's header and claims,
   *  the target URI without its query, and `ath` the token's own hash, signed ES256. */
  private async proof(method: string, url: string): Promise<string> {
    const base64url = (bytes: ArrayBuffer | string) =>
      Buffer.from(typeof bytes === "string" ? bytes : new Uint8Array(bytes)).toString("base64url");
    const target = new URL(url);
    target.search = "";
    target.hash = "";
    const header = { alg: "ES256", jwk: this.publicJwk, typ: "dpop+jwt" };
    const claims = {
      ath: base64url(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(this.token))),
      htm: method,
      htu: target.toString(),
      iat: Math.floor(Date.now() / 1000),
      jti: randomUUID(),
    };
    const signingInput = `${base64url(JSON.stringify(header))}.${base64url(JSON.stringify(claims))}`;
    const signature = await crypto.subtle.sign(
      { hash: "SHA-256", name: "ECDSA" },
      this.privateKey,
      new TextEncoder().encode(signingInput)
    );
    return `${signingInput}.${base64url(signature)}`;
  }

  /** One request of the daemon's own to Dispatch `target`, declaring `contract`, or with no header
   *  for null, with `userAgent` where a row finds its access line by it. */
  async request(
    contract: number | null,
    target: DispatchProcess = "a",
    userAgent?: string
  ): Promise<void> {
    const url = new URL("/api/v1/whoami", baseUrl).href;
    const response = await fetch(url, {
      headers: {
        Authorization: `DPoP ${this.token}`,
        DPoP: await this.proof("GET", url),
        ...pinnedTo(target),
        ...(contract === null ? {} : { "Legion-Daemon-Contract": String(contract) }),
        ...(userAgent === undefined ? {} : { "User-Agent": userAgent }),
      },
    });
    const text = await response.text();
    if (response.status !== 200) {
      throw new Error(`${this.project}'s daemon's whoami answered ${response.status}: ${text}`);
    }
    this.declared = contract;
    this.answeredAt = Date.now();
  }
}

/** A head page of one person on one document, pinned to one process, with its document sockets
 *  routed (`routedPage`), and the socket it was last admitted on. */
export interface DocumentPage {
  readonly login: "alice" | "bob";
  readonly target: DispatchProcess;
  readonly context: BrowserContext;
  readonly page: Page;
  readonly transport: DocumentTransport;
  readonly document: SeededDocument;
  socket: number;
}

/** An issue's spec, by its key and its document's id. */
export interface SeededDocument {
  readonly key: string;
  readonly id: string;
}

/** A fresh issue in the document project whose spec is `spec`. Each create holds a near copy of
 *  the one before, so it is forced past the near-copy gate, which no row here tests. */
export async function seededDocument(title: string, spec = SEED): Promise<SeededDocument> {
  const issue = await createIssue({ force: true, project: DOC_PROJECT, spec, title });
  return { id: issue.primary_artifact_id, key: issue.key };
}

/** The line the status corner shows while the editor declines a document's first list. */
export function holdLine(page: Page): Locator {
  return page.getByTestId("creation-hold-line");
}

/** The page's connection dot, whose name is its state and any pending-edit notice. */
export function connectionStatus(page: Page): Locator {
  return page.getByRole("status", { name: /^(connected|offline|Connecting to the document…)/u });
}

/** Each list inside the page's requirement and check: none while the document holds no widened
 *  content of the page's own. */
export function typedLists(page: Page): Locator {
  return documentEditor(page).locator(
    '[data-proof-block-type="requirement"] ul, [data-proof-block-type="check"] ul'
  );
}

/** The creation word document socket `socket` of `transport` was admitted with: the Stateless
 *  frame the server sends right after Authenticated. */
export function admissionWord(transport: DocumentTransport, socket: number): unknown {
  const word = statelessOn(transport, socket).find((payload) =>
    payload.startsWith(DOCUMENT_CREATION_MESSAGE_PREFIX)
  );
  if (word === undefined) throw new Error(`socket ${socket} was admitted with no creation word`);
  return JSON.parse(word.slice(DOCUMENT_CREATION_MESSAGE_PREFIX.length));
}

/** Waits until the page's socket after the one it was last admitted on is admitted, and keeps it
 *  as the page's: the replacement of a socket a re-check closed. */
export async function readmitted(person: DocumentPage): Promise<void> {
  person.socket = await admittedSocket(person.transport, person.socket);
}

/** Puts the caret at the end of the paragraph `quote` of the block of type `type`, makes a new
 *  paragraph there and types `text`: a list marker, which the editor takes as a list or, while it
 *  declines the document's first one, keeps as text. */
export async function typeInBlock(
  person: DocumentPage,
  type: "requirement" | "check",
  text: string
): Promise<void> {
  const quote = type === "requirement" ? REQUIRED : CHECKED;
  const block = documentEditor(person.page).locator(`[data-proof-block-type="${type}"]`).first();
  await placeCaret(person.page, "after", quote, block);
  await person.page.keyboard.press("Enter");
  await person.page.keyboard.type(text);
}

/** Types `- ` at the start of a new paragraph of the page's requirement: on a document that holds
 *  no widened content while creation is held, the editor declines it and shows the line. */
export function typeListMarker(person: DocumentPage): Promise<void> {
  return typeInBlock(person, "requirement", "- ");
}

/** Presses the shared Undo until the page's requirement and check hold no list. */
export async function undoUntilNoList(person: DocumentPage): Promise<void> {
  const lists = typedLists(person.page);
  // The editor redraws an Undo inside the keydown that `press` waited for, so each count read
  // after a press is the page's answer to that press.
  for (let press = 0; press < 8 && (await lists.count()) > 0; press++) {
    await person.page.keyboard.press("ControlOrMeta+z");
  }
  await expect(lists, "the shared Undo took the page's list out").toHaveCount(0);
}

/** Presses the shared Redo until the page shows a list again. */
export async function redoUntilList(person: DocumentPage): Promise<void> {
  const lists = typedLists(person.page);
  // The editor redraws a Redo inside the keydown that `press` waited for, so each count read
  // after a press is the page's answer to that press.
  for (let press = 0; press < 8 && (await lists.count()) === 0; press++) {
    await person.page.keyboard.press("ControlOrMeta+Shift+z");
  }
  await expect(lists.first(), "the shared Redo put the page's list back").toBeVisible();
}

/** Writes a list holding `text` at the end of the block `blockId` of the page's own Yjs document,
 *  in one transaction of no editor's: the page's provider sends it and its pending sync keeps it,
 *  as it does any update of the document, and no editor plugin judges it. The constructors are the
 *  page's own, taken from the block's first paragraph and its text, since the page's bundle holds
 *  the Yjs the document was made with. */
export async function listPastTheEditor(
  person: DocumentPage,
  blockId: string,
  text: string
): Promise<void> {
  await documentEditor(person.page).evaluate(
    (dom, { blockId, ids, text }) => {
      interface YNode {
        readonly nodeName?: string;
        readonly length: number;
        /** The class the node was made with, which makes another node of its kind. */
        readonly constructor: new (
          name?: string
        ) => YNode;
        getAttribute(name: string): unknown;
        setAttribute(name: string, value: unknown): void;
        insert(index: number, content: unknown): void;
        get(index: number): YNode;
        toArray(): YNode[];
      }
      const handle = window.__dispatchEditorHandles?.get(dom);
      if (handle === undefined) throw new Error("the page's document editor has no handle");
      // An editor state keeps each plugin's state under its key, which its type does not name: the
      // sync plugin's is `y-sync$`, whose `doc` is the connection's document.
      const states = handle.view.state as unknown as Record<
        string,
        | {
            doc?: {
              getXmlFragment(name: string): YNode;
              transact(change: () => void): void;
            };
          }
        | undefined
      >;
      const doc = states["y-sync$"]?.doc;
      if (doc === undefined) throw new Error("the page's document editor holds no Yjs document");
      const find = (node: YNode): YNode | undefined => {
        for (const child of node.toArray()) {
          if (child.nodeName === undefined) continue;
          if (child.getAttribute("blockId") === blockId) return child;
          const inner = find(child);
          if (inner !== undefined) return inner;
        }
        return undefined;
      };
      const block = find(doc.getXmlFragment("prosemirror"));
      if (block === undefined) throw new Error(`the page's document holds no block ${blockId}`);
      const paragraph = block.get(0);
      const Element = paragraph.constructor;
      const Text = paragraph.get(0).constructor;
      const words = new Text();
      words.insert(0, text);
      const inner = new Element("paragraph");
      inner.setAttribute("blockId", ids[2]);
      inner.insert(0, [words]);
      const item = new Element("list_item");
      item.setAttribute("blockId", ids[1]);
      item.setAttribute("label", "•");
      item.setAttribute("listType", "bullet");
      item.setAttribute("spread", false);
      item.insert(0, [inner]);
      const list = new Element("bullet_list");
      list.setAttribute("blockId", ids[0]);
      list.setAttribute("spread", false);
      list.insert(0, [item]);
      doc.transact(() => block.insert(block.length, [list]));
    },
    { blockId, ids: [randomUUID(), randomUUID(), randomUUID()], text }
  );
}

/** An element's attributes as the editor's tree holds them: y-prosemirror writes a node's
 *  attributes as their values are, a list's `spread` a boolean among them. */
type Attributes = Record<string, string | boolean>;

/** An element of the editor's tree named `name`, with `attributes` and holding `children`. */
function element(
  name: string,
  attributes: Attributes,
  children: readonly (Y.XmlElement | Y.XmlText)[]
): Y.XmlElement {
  const made = new Y.XmlElement<Attributes>(name);
  for (const [key, value] of Object.entries(attributes)) made.setAttribute(key, value);
  made.insert(0, [...children]);
  // Yjs types every element's attributes as strings unless told otherwise, and a parent's insert
  // reads none of them.
  const placed = made as unknown as Y.XmlElement;
  return placed;
}

/** A paragraph holding `text`, with a block id of its own as a page mints one. */
function paragraphOf(text: string): Y.XmlElement {
  const words = new Y.XmlText();
  words.insert(0, text);
  return element("paragraph", { blockId: randomUUID() }, [words]);
}

/** A list item holding a paragraph of `text`, as the editor's tree makes one. */
function itemOf(text: string): Y.XmlElement {
  return element(
    "list_item",
    { blockId: randomUUID(), label: "•", listType: "bullet", spread: false },
    [paragraphOf(text)]
  );
}

/** R as a head page presents it: `presentedSchemaCreatable` (web/src/features/doc/schema.ts),
 *  `schemaCreatable` of the manifest with each content entry its own version first creates read as
 *  never created, which is the previous release's R. schema.ts imports the manifest as JSON with no
 *  import attribute, which Node refuses, so the rule is taken over the manifest read from disk. */
export function presentedCreatable(manifest: BlockSchema): number {
  type Versions = BlockSchema["types"][number]["content_versions"];
  const createdBefore = (versions: Versions): Versions =>
    versions === undefined
      ? undefined
      : Object.fromEntries(
          Object.entries(versions).map(([shape, entry]) => [
            shape,
            entry.creatable_since === manifest.version
              ? { ...entry, creatable_since: null }
              : entry,
          ])
        );
  return schemaCreatable({
    ...manifest,
    nodes: manifest.nodes?.map((node) => ({
      ...node,
      content_versions: createdBefore(node.content_versions),
    })),
    types: manifest.types.map((type) => ({
      ...type,
      content_versions: createdBefore(type.content_versions),
    })),
  });
}

/** One close of a test client's socket: which of its sockets, and the code and reason. */
export interface ClientClose {
  readonly socket: number;
  readonly code: number;
  readonly reason: string;
}

/** What the room answered one frame of a test client: the SyncStatus it acknowledged it with, a
 *  refusal's payload, and the close of the socket the frame went out on, each where it came. */
export interface FrameAnswer {
  readonly status?: number;
  readonly refusal?: string;
  readonly close?: ClientClose;
}

/** Node's WebSocket (undici) takes the headers of the request that opens it, as a signed-in page's
 *  socket carries its cookie and origin, which the DOM's constructor type does not name. */
const NodeWebSocket = WebSocket as unknown as new (
  url: string,
  init: { readonly headers: Readonly<Record<string, string>> }
) => WebSocket;

/** A document-socket test client of one document, signed in as one person and pinned to one
 *  process: it presents this release's schema version and the creatable version a head page
 *  presents (`presentedCreatable`), authenticates as a page does, sends SyncStep1 and keeps the
 *  room's state in a Yjs document of its own (`doc`), and sends no other frame than those a row
 *  builds. Each reconnect is a socket of its own, numbered from 0. */
export class TestClient {
  readonly frames: DocumentFrame[] = [];
  readonly closes: ClientClose[] = [];
  readonly doc = new Y.Doc();
  private socket: WebSocket | undefined;
  private current = -1;

  constructor(
    readonly target: DispatchProcess,
    readonly artifactId: string,
    readonly login: "alice" | "bob"
  ) {}

  /** Opens a socket of its own and resolves once the process admitted it and sent the room's
   *  state, failing where the socket closed first. */
  async connect(): Promise<void> {
    this.current += 1;
    const socket = this.current;
    const manifest = manifestOf("a");
    const query = new URLSearchParams({
      schema_creatable: String(presentedCreatable(manifest)),
      schema_version: String(manifest.version),
    });
    const opened = new NodeWebSocket(
      `${baseUrl.replace(/^http/u, "ws")}/ws/doc/${encodeURIComponent(this.artifactId)}?${query}`,
      { headers: { ...(await userHeaders(this.login)), ...pinnedTo(this.target) } }
    );
    opened.binaryType = "arraybuffer";
    this.socket = opened;
    opened.addEventListener("open", () => {
      opened.send(
        Uint8Array.from(
          frameOf(this.artifactId, MessageType.Auth, (encoder) => {
            writeVarUint(encoder, 0);
            writeVarString(encoder, String(manifest.version));
          })
        )
      );
      opened.send(
        Uint8Array.from(
          frameOf(this.artifactId, MessageType.Sync, (encoder) => {
            writeVarUint(encoder, 0);
            writeVarUint8Array(encoder, Y.encodeStateVector(this.doc));
          })
        )
      );
    });
    opened.addEventListener("message", (event: MessageEvent<ArrayBuffer>) => {
      const frame = documentFrame(
        Buffer.from(new Uint8Array(event.data)),
        "server",
        this.frames.length,
        socket
      );
      this.frames.push(frame);
      if ((frame.sync === "step2" || frame.sync === "update") && frame.update !== undefined) {
        Y.applyUpdate(this.doc, frame.update);
      }
    });
    opened.addEventListener("close", (event) => {
      this.closes.push({ code: event.code, reason: event.reason, socket });
    });
    await expect
      .poll(() => this.admitted(socket) || this.closes.some((close) => close.socket === socket), {
        message: `the test client's socket ${socket} on Dispatch ${this.target.toUpperCase()} was answered`,
        timeout: 30_000,
      })
      .toBe(true);
    expect(
      this.admitted(socket),
      `the test client's socket ${socket} was admitted and synced, not closed: ${JSON.stringify(this.closes)}`
    ).toBe(true);
  }

  private admitted(socket: number): boolean {
    const on = this.frames.filter((frame) => frame.socket === socket);
    return on.some((frame) => frame.auth?.kind === 2) && on.some((frame) => frame.sync === "step2");
  }

  /** The scope its latest socket was admitted with: `read-write` for a writable one. */
  scope(): string | undefined {
    return this.frames.find((frame) => frame.socket === this.current && frame.auth?.kind === 2)
      ?.auth?.scope;
  }

  /** The creation word its latest socket was admitted with, as the server wrote it: the payload of
   *  the Stateless frame right after Authenticated, after its prefix. */
  word(): string {
    const on = this.frames.filter((frame) => frame.socket === this.current);
    const next = on[on.findIndex((frame) => frame.auth?.kind === 2) + 1];
    const payload = next?.stateless ?? "";
    expect(
      payload.startsWith(DOCUMENT_CREATION_MESSAGE_PREFIX),
      `the frame right after the test client's admission is its creation word, not ${JSON.stringify(payload)}`
    ).toBe(true);
    return payload.slice(DOCUMENT_CREATION_MESSAGE_PREFIX.length);
  }

  /** Sends `update` in an Update frame on its latest socket and waits for no answer: a frame the
   *  room keeps as a guarded part until the predecessor it waits on arrives. */
  sendOnly(update: Uint8Array): void {
    this.socket?.send(
      Uint8Array.from(
        frameOf(this.artifactId, MessageType.Sync, (encoder) => {
          writeVarUint(encoder, 2);
          writeVarUint8Array(encoder, update);
        })
      )
    );
  }

  /** Sends `update` in an Update frame on its latest socket and answers what the room answered:
   *  its acknowledgement, or a close, with a refusal's payload where one came before it. */
  async send(update: Uint8Array): Promise<FrameAnswer> {
    const from = this.frames.length;
    const socket = this.current;
    this.sendOnly(update);
    let answered: FrameAnswer | undefined;
    await expect
      .poll(
        () => {
          const after = this.frames.slice(from).filter((frame) => frame.socket === socket);
          const status = after.find((frame) => frame.status !== undefined)?.status;
          const close = this.closes.find((each) => each.socket === socket);
          if (status !== 1 && close === undefined) return false;
          const refused = after
            .find((frame) => frame.stateless?.startsWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX))
            ?.stateless?.slice(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX.length);
          answered = {
            ...(status === undefined ? {} : { status }),
            ...(refused === undefined ? {} : { refusal: refused }),
            ...(close === undefined ? {} : { close }),
          };
          return true;
        },
        { message: "the room answered the test client's frame", timeout: 30_000 }
      )
      .toBe(true);
    if (answered === undefined) throw new Error("the room answered the test client's frame");
    return answered;
  }

  /** Waits until a re-check closed its latest socket as one whose admission it revoked. */
  async revoked(): Promise<void> {
    await expect
      .poll(
        () =>
          this.closes.some(
            (close) =>
              close.socket === this.current && close.code === DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE
          ),
        { message: "a re-check closed the test client's socket", timeout: 30_000 }
      )
      .toBe(true);
  }

  close(): void {
    this.socket?.close(1000);
  }

  /** The element of its copy of the document whose block id is `blockId`. */
  block(blockId: string): Y.XmlElement {
    const find = (node: Y.XmlFragment | Y.XmlElement): Y.XmlElement | undefined => {
      for (const child of node.toArray()) {
        if (!(child instanceof Y.XmlElement)) continue;
        if (child.getAttributes().blockId === blockId) return child;
        const inner = find(child);
        if (inner !== undefined) return inner;
      }
      return undefined;
    };
    const found = find(this.doc.getXmlFragment("prosemirror"));
    if (found === undefined) throw new Error(`the test client's copy holds no block ${blockId}`);
    return found;
  }

  /** The first list inside the block `blockId` of its copy. */
  listIn(blockId: string): Y.XmlElement {
    const list = this.block(blockId)
      .toArray()
      .find(
        (child): child is Y.XmlElement =>
          child instanceof Y.XmlElement && child.nodeName === "bullet_list"
      );
    if (list === undefined)
      throw new Error(`block ${blockId} of the test client's copy holds no list`);
    return list;
  }

  /** The update of one local transaction of its copy that puts `node` at the end of `parent`. */
  private appended(parent: Y.XmlElement, node: Y.XmlElement): Uint8Array {
    return changeOf(this.doc, () => parent.insert(parent.length, [node])).update;
  }

  /** The update that puts a list of one item, `text`, at the end of the block `blockId`. */
  listInto(blockId: string, text: string): Uint8Array {
    return this.appended(
      this.block(blockId),
      element("bullet_list", { blockId: randomUUID(), spread: false }, [itemOf(text)])
    );
  }

  /** The update that puts a paragraph of `text` at the end of the block `blockId`. */
  paragraphInto(blockId: string, text: string): Uint8Array {
    return this.appended(this.block(blockId), paragraphOf(text));
  }

  /** The update that puts an item of `text` at the end of the first list of the block `blockId`. */
  itemInto(blockId: string, text: string): Uint8Array {
    return this.appended(this.listIn(blockId), itemOf(text));
  }
}

/** Each re-check's counts on one process (`GET /api/v1/artifacts/_test/schema-rechecks`): the
 *  passes it ran and the ticks a hold let go by. */
interface RecheckCounts {
  readonly passes: number;
  readonly skipped: number;
}

async function recheckCounts(target: DispatchProcess): Promise<RecheckCounts> {
  const counted = await processRequest(target, "GET", "/api/v1/artifacts/_test/schema-rechecks");
  expect(
    counted.status,
    `Dispatch ${target.toUpperCase()}'s re-check counts: ${counted.body}`
  ).toBe(200);
  return JSON.parse(counted.body) as RecheckCounts;
}

/** Waits until a re-check pass that began after this call has run on each of `targets`: two
 *  passes more than each counts now, since the first may have begun before. */
export async function afterRecheck(...targets: readonly DispatchProcess[]): Promise<void> {
  const before = await Promise.all(targets.map(recheckCounts));
  await expect
    .poll(
      async () => {
        const now = await Promise.all(targets.map(recheckCounts));
        return now.every((counts, at) => counts.passes >= (before[at]?.passes ?? 0) + 2);
      },
      {
        message: `a re-check pass that began after the change ran on ${targets.join(" and ")}`,
        timeout: 30_000,
      }
    )
    .toBe(true);
}

/** Holds `target`'s re-check and waits until it let a tick go by, so no pass runs there from now
 *  until `releaseRecheck`. */
export async function holdRecheck(target: DispatchProcess): Promise<void> {
  const held = await processRequest(target, "POST", "/api/v1/_test/schema-recheck/hold");
  expect(held.status, `hold Dispatch ${target.toUpperCase()}'s re-check: ${held.body}`).toBe(200);
  const { skipped } = JSON.parse(held.body) as RecheckCounts;
  await expect
    .poll(async () => (await recheckCounts(target)).skipped, {
      message: `Dispatch ${target.toUpperCase()}'s held re-check let a tick go by`,
      timeout: 30_000,
    })
    .toBeGreaterThan(skipped);
}

/** Lets `target`'s held re-check run its passes again. */
export async function releaseRecheck(target: DispatchProcess): Promise<void> {
  const released = await processRequest(target, "POST", "/api/v1/_test/schema-recheck/release");
  expect(
    released.status,
    `release Dispatch ${target.toUpperCase()}'s re-check: ${released.body}`
  ).toBe(200);
}

/** Makes `target`'s next read of the creation hold fail at `read`, whichever writer makes it. */
export async function failHoldRead(
  target: DispatchProcess,
  read: "declarations" | "legion_settings"
): Promise<void> {
  const armed = await processRequest(target, "POST", "/api/v1/_test/creation-hold/fail", { read });
  expect(armed.status, `fail Dispatch ${target.toUpperCase()}'s ${read} read: ${armed.body}`).toBe(
    204
  );
}

/** One named daemon of a landing line's rows: its number or `none`, and whether it lapsed. */
export interface LandingRow {
  readonly project: string;
  readonly contract: number | "none";
  readonly lapsed: boolean;
}

/** A `dispatch-first-widened-content/v1` line: the writer, the rows the judging read saw, and the
 *  time taken after that read. */
export interface LandingLine {
  readonly writer: string;
  readonly rows: readonly LandingRow[];
  readonly at: string;
}

/** A `dispatch-daemon-declaration/v1` line: the project, its old and new number, and when. */
export interface DeclarationLine {
  readonly project: string;
  readonly old: number | "none";
  readonly new: number | "none";
  readonly at: string;
}

/** Every JSON line of `schema` Dispatch `target` wrote to its stderr since the run began. */
function judgedLines(target: DispatchProcess, schema: string): unknown[] {
  return processLogLines(target).flatMap((line) =>
    line.startsWith("{") && line.includes(`"schema":"${schema}"`) ? [JSON.parse(line)] : []
  );
}

export function landingLines(target: DispatchProcess): LandingLine[] {
  return judgedLines(target, "dispatch-first-widened-content/v1") as LandingLine[];
}

export function declarationLines(target: DispatchProcess): DeclarationLine[] {
  return judgedLines(target, "dispatch-daemon-declaration/v1") as DeclarationLine[];
}

/** The access lines of Dispatch `target` of requests that carried `userAgent`. */
export function accessLines(target: DispatchProcess, userAgent: string): string[] {
  return processLogLines(target).filter(
    (line) => line.includes('msg="dispatch: request"') && line.includes(`user_agent=${userAgent} `)
  );
}

/** What a server writer's widened write left: its answer, how a row reads that it stored nothing,
 *  and a later list in the document it gave its first one. */
export interface WriterRun {
  readonly answer: Answer;
  readonly storedNothing: () => Promise<void>;
  readonly later: () => Promise<Answer>;
}

/** One server writer of case 2's inventory, and the writer its landing line names: the route
 *  pattern its request came by, as the access line's `route` names it. */
export interface ServerWriter {
  readonly name: string;
  readonly landing: string;
  run(caller: Caller, process: DispatchProcess): Promise<WriterRun>;
}

/** A writer's write into document `id`, which already exists, as `caller` on `process`: it
 *  stored nothing where the text the document answers and its read floor are as they were. */
async function inDocument(
  id: string,
  caller: Caller,
  process: DispatchProcess,
  write: () => Promise<Answer>
): Promise<WriterRun> {
  const before = await storedMarkdown(id);
  return {
    answer: await write(),
    later: () => editInto(id, "r1", "- A later list.", caller, process),
    storedNothing: async () => {
      expect(await storedMarkdown(id), "the refused write stored nothing").toBe(before);
      expect(await floorOf(id), "the refused write left no read floor").toBe("none");
    },
  };
}

/** The head of document `id`'s stored history. */
async function storedHead(id: string): Promise<string> {
  return await sql(
    `select coalesce(max(version), 0) from doc_updates where artifact_id = ${sqlLiteral(id)}`
  );
}

/** Each writer of case 2's inventory, through its route (Task 17's writer table): the edits route,
 *  a reading it inserts into a decision, a suggestion's accept, a replacement of a document's whole
 *  text, a new issue's spec and a new document seeded with a list, and a rebuild from supplied
 *  markdown. Each makes the document it writes, then writes a list inside a requirement: the
 *  document's first widened content. */
export const serverWriters: readonly ServerWriter[] = [
  {
    landing: "/api/v1/artifacts/{id}/edits",
    name: "the edits route",
    run: async (caller, process) => {
      const { id } = await seededDocument("Written through the edits route");
      return inDocument(id, caller, process, () =>
        editInto(id, "r1", "- Listed by the edits route.", caller, process)
      );
    },
  },
  {
    landing: "/api/v1/artifacts/{id}/edits",
    name: "a reading the edits route inserts into a decision",
    run: async (caller, process) => {
      const { id } = await seededDocument("A reading inserted into a decision");
      return inDocument(id, caller, process, () =>
        editInto(
          id,
          "d1",
          ":::reading{#rd1}\nThe agent reads it as Friday.\n\n- Listed in the reading.\n:::",
          caller,
          process
        )
      );
    },
  },
  {
    landing: "/api/v1/comments/{id}/accept",
    name: "a suggestion's accept",
    run: async (caller, process) => {
      const { id, key } = await seededDocument("A suggestion's accept");
      const suggestion = await createComment(key, {
        anchor: { artifact: "spec", quote: REQUIRED },
        body: "List what it names.",
        suggestion: { replace_with: `${REQUIRED}\n\n- Suggested in the requirement.` },
      });
      return inDocument(id, caller, process, () =>
        answer("POST", `/api/v1/comments/${suggestion.id}/accept`, { body: {}, caller, process })
      );
    },
  },
  {
    landing: "/api/v1/issues/{key}/artifacts",
    name: "a replacement of a document's whole text",
    run: async (caller, process) => {
      const { key } = await seededDocument("A replacement of the whole text");
      const notes = await createIssueArtifact(key, { content: NOTES, name: "notes.md" });
      const precondition = await documentBase(notes.artifact.id);
      return inDocument(notes.artifact.id, caller, process, () =>
        answer("POST", `/api/v1/issues/${key}/artifacts`, {
          body: { content: LISTED_NOTES, name: "notes.md", precondition },
          caller,
          process,
        })
      );
    },
  },
  {
    landing: "/api/v1/issues",
    name: "a new issue whose spec holds a list",
    run: async (caller, process) => {
      const before = (await listIssues(DOC_PROJECT)).length;
      const answered = await answer("POST", "/api/v1/issues", {
        body: { force: true, project: DOC_PROJECT, spec: LISTED_SEED, title: "Seeded with a list" },
        caller,
        process,
      });
      return {
        answer: answered,
        later: () =>
          editInto(
            String(answered.body.primary_artifact_id),
            "r1",
            "- A later list.",
            caller,
            process
          ),
        storedNothing: async () => {
          expect((await listIssues(DOC_PROJECT)).length, "the refused create made no issue").toBe(
            before
          );
        },
      };
    },
  },
  {
    landing: "/api/v1/issues/{key}/artifacts",
    name: "a new document that holds a list",
    run: async (caller, process) => {
      const { key } = await seededDocument("A document seeded with a list");
      const before = (await listIssueArtifacts(key)).length;
      const answered = await answer("POST", `/api/v1/issues/${key}/artifacts`, {
        body: { content: LISTED_NOTES, name: "listed.md" },
        caller,
        process,
      });
      const made = answered.body.artifact;
      return {
        answer: answered,
        later: () =>
          editInto(
            typeof made === "object" && made !== null && "id" in made ? String(made.id) : "",
            "r1",
            "- A later list.",
            caller,
            process
          ),
        storedNothing: async () => {
          expect(
            (await listIssueArtifacts(key)).length,
            "the refused create made no document"
          ).toBe(before);
        },
      };
    },
  },
  {
    landing: "/api/v1/artifacts/{id}/rebuild",
    name: "a rebuild from supplied markdown",
    run: async (caller, process) => {
      const { id } = await seededDocument("A rebuild from supplied markdown");
      // A rebuild takes only a document whose stored history cannot load: one update that does
      // not decode, stored past the head as a corrupt row is.
      await sql(
        `insert into doc_updates (artifact_id, version, update, content_changed)
           select ${sqlLiteral(id)}, coalesce(max(version), 0) + 1, '\\xff'::bytea, true
           from doc_updates where artifact_id = ${sqlLiteral(id)}`
      );
      const head = await storedHead(id);
      return {
        answer: await answer("POST", `/api/v1/artifacts/${id}/rebuild`, {
          body: { markdown: LISTED_SEED },
          caller,
          process,
        }),
        later: () => editInto(id, "r1", "- A later list.", caller, process),
        storedNothing: async () => {
          expect(await storedHead(id), "the refused rebuild stored nothing").toBe(head);
          expect(await floorOf(id), "the refused rebuild left no read floor").toBe("none");
        },
      };
    },
  },
];

/** One row's state: its daemons, which the harness renews once a period, and the pages and test
 *  clients it opened, which `end` closes. */
export class Case8 {
  private readonly daemons: LegionDaemon[] = [];
  private readonly pages: DocumentPage[] = [];
  private readonly clients: TestClient[] = [];
  private readonly failures: unknown[] = [];
  private readonly renewals = setInterval(() => {
    for (const daemon of this.daemons) {
      if (daemon.renewing && daemon.declared !== undefined) {
        daemon.request(daemon.declared).catch((error: unknown) => this.failures.push(error));
      }
    }
  }, PERIOD_MS);

  /** Starts both processes on the rows' period and heartbeat and makes the rows' projects. */
  static async start(): Promise<Case8> {
    await startCase8Processes();
    await makeProjects();
    return new Case8();
  }

  async daemon(project: string): Promise<LegionDaemon> {
    const daemon = await LegionDaemon.of(project);
    this.daemons.push(daemon);
    return daemon;
  }

  /** Opens `document`'s spec as `login` in a context pinned to `target`, and waits until its
   *  socket is admitted and synced. */
  async open(
    browser: Browser,
    login: "alice" | "bob",
    target: DispatchProcess,
    document: SeededDocument
  ): Promise<DocumentPage> {
    const context = await browser.newContext();
    await pinContext(context, target);
    await signIn(context, login);
    const { page, transport } = await routedPage(context);
    const person: DocumentPage = { context, document, login, page, socket: -1, target, transport };
    this.pages.push(person);
    await openSpec(page, document.key, REQUIRED);
    await readmitted(person);
    return person;
  }

  /** A test client of `document` signed in as `login` on `target`, admitted. */
  async client(
    target: DispatchProcess,
    document: SeededDocument,
    login: "alice" | "bob" = "bob"
  ): Promise<TestClient> {
    const client = new TestClient(target, document.id, login);
    this.clients.push(client);
    await client.connect();
    return client;
  }

  /** Stops the renewals, closes every client and page, and fails on a renewal that failed. */
  async end(): Promise<void> {
    clearInterval(this.renewals);
    for (const client of this.clients) client.close();
    for (const person of this.pages) await person.context.close();
    if (this.failures.length > 0) throw this.failures[0];
  }
}
