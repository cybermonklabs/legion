import { mock, test } from "bun:test";
import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import * as os from "node:os";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import * as playwright from "@playwright/test";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";
import {
  compiledSchemaCreatable as creatable,
  compiledBlockSchema as manifest,
} from "../../web/src/features/doc/schema";
import * as wire from "../tools/raw-document-socket";
import { productionReadIssue } from "./production-read-issue";
import { UnknownEvidence } from "./production-read-receipt";
import { fixtureRegistrySample } from "./production-registry.fixture";
import type { RegistryPhase, RegistryRead } from "./production-registry-evidence";
import { fixtureRoute, fixtureRouteSha256 } from "./production-route.fixture";

const fault = process.env.COMMAND_ONE_FIXTURE;
const origin = fixtureRoute.origin;
assert.equal(process.env.DISPATCH_URL, origin);
const commit = process.env.DISPATCH_CHECK_S2_COMMIT;
const staging = process.env.DISPATCH_CHECK_KUBE_CONTEXT === "none";
const flag = staging ? "on" : "project";
const preference = 'return=representation; include="dispatch-recipients"';
const recipients = { known: true, items: [], event_ids: [] };
const actor = { kind: "session", id: "fixture-agent" };
const at = new Date().toISOString();

interface Document {
  id: string;
  issue: string;
  surface: string;
  markdown: string;
  count: number;
  deleted: boolean;
  justRestored: boolean;
  offlineEdit?: Uint8Array;
}

const documents: Document[] = [];
const requests: string[] = [];
const events: {
  action: string;
  surface?: string;
  status?: number;
  markdown?: string;
  count?: number;
  eligible?: boolean;
}[] = [];
const slug = "check-doc";
function artifact(doc: Document) {
  return {
    id: doc.id,
    slug,
    name: slug,
    kind: "doc",
    issue_key: doc.issue,
    project: doc.issue.split("-")[0],
    session_id: null,
    primary: false,
    created_by: actor,
    created_at: at,
    versions: [{ number: 1 }],
    ...(doc.deleted ? { deleted_at: at, deleted_by: actor } : {}),
  };
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const url = new URL(request.url);
    const { method } = request;
    requests.push(`${method} ${url.pathname}`);
    if (url.pathname === "/healthz") {
      return Response.json({
        commit,
        fleet_commit: commit,
        document_delete: flag,
        fleet_pods: [{ pod: "safe-delete-0", commit, document_delete: flag }],
      });
    }
    if (url.pathname === "/api/v1/whoami") {
      return Response.json({
        kind: "agent",
        owner: "fixture",
        session: actor.id,
        service: null,
        project: null,
        scopes: ["person"],
        cut: null,
        sign_in_required: false,
      });
    }
    if (url.pathname === "/api/v1/schema/blocks") {
      if (fault !== "changed-served-manifest") return Response.json(manifest);
      const changed =
        events.at(-1)?.action === "authenticate" &&
        !events.some(({ action }) => action === "page-step-1-after-auth");
      events.push({ action: changed ? "serve changed manifest" : "serve manifest" });
      return Response.json(changed ? { ...manifest, version: manifest.version + 1 } : manifest);
    }
    if (url.pathname === "/api/v1/issues" && method === "POST") {
      const { project, title } = (await request.json()) as { project: string; title: string };
      const ordinal = documents.length + 1;
      const issue = `${project}-${ordinal}`;
      documents.push({
        issue,
        id: `8c032166-a618-47cb-8598-${String(ordinal).padStart(12, "0")}`,
        surface: project === "OTHER" ? "other" : title.split(" ")[2],
        markdown: "",
        count: 0,
        deleted: false,
        justRestored: false,
      });
      return Response.json({ key: issue }, { status: 201 });
    }
    const [, , , type, key, suffix, suffixArg] = url.pathname.split("/");
    const doc = documents.find((entry) => (type === "issues" ? entry.issue : entry.id) === key);
    assert(doc, `Unexpected fixture route: ${method} ${url.pathname}`);
    if (type === "issues") {
      if (suffix === "artifacts" && method === "POST") {
        doc.markdown = ((await request.json()) as { content: string }).content;
        return Response.json(
          { artifact: artifact(doc) },
          { status: 201, headers: { "Dispatch-Update-Receipt": "1" } }
        );
      }
      if (suffix === "comments") return Response.json([]);
      if (suffix === "artifacts") {
        return Response.json(
          suffixArg
            ? artifact(doc)
            : doc.deleted && !url.searchParams.has("include_deleted")
              ? []
              : [artifact(doc)]
        );
      }
      return Response.json({
        key: doc.issue,
        title: slug,
        status: "in_progress",
        artifacts: doc.deleted ? [] : [artifact(doc)],
        open_asks: [],
      });
    }
    if (method === "DELETE" && suffix === undefined) {
      assert(!doc.deleted);
      doc.deleted = true;
      doc.count += 1;
      const prefer = request.headers.get("Prefer");
      if (prefer === null && doc.surface === "page") return new Response(null, { status: 204 });
      assert.equal(prefer, preference);
      return Response.json(
        { value: null, write_recipients: recipients },
        { headers: { "Preference-Applied": preference } }
      );
    }
    if (method === "POST" && suffix === "restores") {
      assert(doc.deleted);
      doc.deleted = false;
      doc.justRestored = true;
      const key = request.headers.get("Idempotency-Key");
      if (doc.surface !== "page") assert(key);
      return Response.json(
        { ...artifact(doc), write_recipients: recipients },
        { headers: key ? { "Idempotency-Key": key } : {} }
      );
    }
    if (method === "POST" && suffix === "edits") {
      assert.match(await request.text(), /E-8c032166/u);
      return Response.json(
        { code: "DOCUMENT_DELETED_SINCE_READ", error: "stale count" },
        { status: 409 }
      );
    }
    if (method === "GET" && suffix === "text") {
      if (doc.surface === "page" && fault === "unreadable") {
        return Response.json({ code: "NOT_FOUND" }, { status: 404 });
      }
      if (doc.deleted) return Response.json({ code: "ARTIFACT_DELETED" }, { status: 410 });
      const eligible = !(doc.surface === "page" && fault === "ineligible");
      const markdown =
        doc.justRestored && doc.surface === "page" && fault === "changed"
          ? `${doc.markdown}\nNot in the pre-delete text.`
          : doc.markdown;
      events.push({
        action: doc.justRestored ? "restored" : "read",
        surface: doc.surface,
        status: 200,
        markdown,
        count: doc.count,
        eligible,
      });
      return Response.json({
        markdown,
        unsettled: false,
        delete_count: doc.count,
        document_delete: eligible,
      });
    }
    if (method === "GET" && suffix === "versions") return Response.json({ markdown: doc.markdown });
    if (method === "GET" && suffix === undefined) return Response.json(artifact(doc));
    throw new Error(`Unexpected fixture route: ${method} ${url.pathname}`);
  },
});

// Deployment preflight requires HTTPS; only the transport is redirected to loopback.
const nativeFetch = globalThis.fetch;
globalThis.fetch = Object.assign(
  (input: RequestInfo | URL, init?: RequestInit) => {
    const request = new Request(input, init);
    const url = new URL(request.url);
    assert.equal(url.origin, origin);
    return nativeFetch(new URL(url.pathname + url.search, server.url), {
      method: request.method,
      headers: request.headers,
      body: request.body,
      redirect: "manual",
      signal: request.signal,
    });
  },
  { preconnect: nativeFetch.preconnect }
);

function frame(id: string, type: MessageType, body: (encoder: Encoder) => void) {
  const encoder = createEncoder();
  writeVarString(encoder, id);
  writeVarUint(encoder, type);
  body(encoder);
  return Buffer.from(toUint8Array(encoder));
}

interface PageResponse {
  request(): { method(): string };
  url(): string;
  status(): number;
  json(): Promise<unknown>;
}

class FixturePage extends EventEmitter {
  doc?: Document;
  offline = false;
  socket?: EventEmitter;
  pending?: (response: PageResponse) => void;

  async goto(url: string) {
    const [, route, issue] = new URL(url).pathname.split("/");
    if (route === "unsent-edits") return;
    const doc = documents.find((entry) => entry.issue === issue);
    assert(doc);
    this.doc = doc;
    if (!this.socket) {
      this.socket = Object.assign(new EventEmitter(), {
        url: () =>
          `${origin}/ws/doc/${doc.id}?delete_count=${doc.count}&web_capabilities=document-delete&schema_version=${manifest.version}&schema_creatable=${creatable}`,
      });
      this.emit("websocket", this.socket);
      events.push({ action: "authenticate", surface: doc.surface });
      this.socket.emit("framereceived", {
        payload: frame(doc.id, MessageType.Auth, (encoder) => {
          writeVarUint(encoder, 2);
          writeVarString(encoder, "read-write");
        }),
      });
    }
  }
  getByRole(role: string) {
    return role === "dialog" ? this.getByTestId("confirm-delete") : { press: async () => {} };
  }
  getByTestId(id: string) {
    return {
      getByRole: () => ({
        click: async () => {
          if (id === "artifact-header") return;
          assert(this.doc && this.pending);
          const restore = id === "deleted-document";
          const method = restore ? "POST" : "DELETE";
          const url = `${origin}/api/v1/artifacts/${this.doc.id}${restore ? "/restores" : ""}`;
          const response = await fetch(url, { method });
          this.pending({
            request: () => ({ method: () => method }),
            url: () => url,
            status: () => response.status,
            json: () => response.json(),
          });
        },
      }),
    };
  }
  waitForResponse(predicate: (response: PageResponse) => boolean) {
    const { promise, resolve } = Promise.withResolvers<PageResponse>();
    this.pending = (response) => {
      assert(predicate(response));
      resolve(response);
    };
    return promise;
  }
  keyboard = {
    insertText: async (text: string) => {
      assert(this.doc && this.socket);
      const doc = this.doc;
      const fragment = new Y.Doc();
      fragment.getXmlFragment("prosemirror").insert(0, [new Y.XmlText(text)]);
      const update = Y.encodeStateAsUpdate(fragment);
      fragment.destroy();
      if (this.offline) {
        doc.offlineEdit = update;
        return;
      }
      doc.markdown += `\n${text}`;
      doc.justRestored = false;
      this.socket.emit("framesent", {
        payload: frame(doc.id, MessageType.Sync, (encoder) => {
          writeVarUint(encoder, 2);
          writeVarUint8Array(encoder, update);
        }),
      });
      this.socket.emit("framereceived", {
        payload: frame(doc.id, MessageType.Stateless, (encoder) => {
          writeVarString(encoder, `dispatch-stored-update:${doc.count ? 3 : 2}`);
        }),
      });
      this.socket.emit("framereceived", {
        payload: frame(doc.id, MessageType.SyncStatus, (encoder) => writeVarUint(encoder, 1)),
      });
    },
  };
  async evaluate(action: () => void) {
    const source = String(action);
    if (source.includes("dispatch-check-close-codes")) return this.doc?.count ? [4410] : [];
    this.offline = source.includes("dispatch-check-offline");
  }
  context() {
    return { cookies: async () => [] };
  }
  async route() {}
  async addInitScript() {}
  async close() {}
}

const realOS = { ...os };
mock.module("node:os", () => ({ ...realOS, hostname: () => fixtureRoute.kube.host }));
mock.module("./production-route-pin", () => ({ productionRouteSha256: fixtureRouteSha256 }));
mock.module("./production-read", () => ({
  readRegistryForPhase: async (
    runId: string,
    phase: RegistryPhase,
    served: RegistryRead["served"]
  ) => {
    events.push({ action: phase });
    if (fault === "denied-registry")
      throw new UnknownEvidence("registry fixture denied the SELECT");
    if (phase === "page-step-1-after-auth") {
      if (fault === "missing-registry-sample") {
        throw new UnknownEvidence("the second registry read returned no receipt");
      }
      if (fault === "changed-registry-pair") {
        return fixtureRegistrySample(runId, origin, productionReadIssue, phase, {
          version: served.version + 1,
          creatable: served.creatable,
        });
      }
    }
    const evidence = fixtureRegistrySample(runId, origin, productionReadIssue, phase, served);
    if (fault === "late-registry" && !phase.endsWith("-after-auth")) {
      evidence.requestedAt = evidence.capturedAt - 60_000;
    }
    return evidence;
  },
}));
const actualPlaywright = { ...playwright };
mock.module(import.meta.resolve("@playwright/test"), () => ({
  ...actualPlaywright,
  expect: () => ({
    toContainText: async () => {},
    toHaveText: async () => {},
    toHaveAttribute: async () => {},
    toBeVisible: async () => {},
  }),
  test: Object.assign(
    (name: string, callback: (fixture: { browser: object }) => Promise<void>) =>
      test(name, async () => {
        try {
          await callback({ browser: {} });
        } finally {
          server.stop(true);
          await Bun.write(
            `${process.env.DISPATCH_CHECK_DIR}/fixture-observations.json`,
            JSON.stringify({ events, requests })
          );
        }
      }),
    actualPlaywright.test
  ),
}));
mock.module(import.meta.resolve("../bearer-browser"), () => ({
  openBearerContext: async () => {
    events.push({ action: "open browser" });
    return { newPage: async () => new FixturePage(), close: async () => {} };
  },
}));
mock.module(import.meta.resolve("../kept-edits"), () => ({
  keptEditsPanel: () => ({ getByTestId: () => ({ filter: () => ({}) }) }),
  storedRows: async (page: FixturePage) => {
    assert(page.doc?.offlineEdit);
    return [{ clientId: 1, seq: 1, deletes: 0, update: page.doc.offlineEdit }];
  },
}));
mock.module(import.meta.resolve("../tools/raw-document-socket"), () => ({
  ...wire,
  rawDocumentSocket: async (_origin: string, _bearer: string, url: URL) =>
    url.searchParams.has("web_capabilities")
      ? { status: 101, closeCode: 4410, sent: false, writeReceipts: [] }
      : { status: 409, code: "EARLIER_PAGE_REFUSED", sent: false, writeReceipts: [] },
}));

// The spec registers its test as soon as it loads, so install the test doubles first.
await import("./production-delete-check.spec");
