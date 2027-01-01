import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import ts from "typescript";
import { analyze } from "./analyze";
import { checks } from "./project";

const root = mkdtempSync(join(tmpdir(), "arch-connect-ts-fixtures."));
const plugin = "packages/pi-envoy/src";
const sources = {
  route: `
    export function read(origin: string, issue: { key: string }, version: number) {
      return fetch(\`${"${origin}"}/api/v2/issues/\${encodeURIComponent(issue.key)}/versions/\${version}?view=all\`);
    }
    export function outer() { return read("https://example.test", { key: "INFRA-1" }, 2); }
  `,
  contract: `
    import { routes as generated } from "@legion/contracts/routes";
    export function write(id: string) {
      const route = generated.write;
      return fetch(route.path(id), { method: route.method });
    }
  `,
  socket: `
    const RelaySocket = WebSocket as unknown as new (url: string) => WebSocket;
    const relayUrl = (origin: string, session: string) => origin + "/v1/sessions/" + encodeURIComponent(session) + "/relay";
    export function connect(origin: string, session: string) {
      return new RelaySocket(relayUrl(origin, session).replace(/^http/, "ws"));
    }
  `,
  nats: `
    import type { NatsConnection } from "@nats-io/nats-core";
    import { topic } from "@legion/contracts/routes";
    export function notify(nc: NatsConnection, issue: string) { nc.publish(topic(issue)); }
    export function listen(nc: NatsConnection) { nc.subscribe(topic("*"), { callback: (_error, message) => message.respond() }); }
    export function ask(nc: NatsConnection, issue: string) { return nc.request(topic(issue)); }
  `,
  connect: `
    import { connect } from "@nats-io/transport-node";
    import type { NatsConnection } from "@nats-io/nats-core";
    export async function direct() { return await connect({ servers: "nats://example.test" }); }
    export async function dialed(dial: typeof connect = connect) { const pending = dial(); return await pending; }
    export function bounded(open: (options: { servers?: string }) => Promise<NatsConnection>) { return open({}); }
    export function notNats(open: () => Promise<string>) { return open(); }
  `,
  open: `
    export function forward(url: string) { return fetch(url); }
    export function scan() { return fetch(process.env.ENDPOINT!); }
  `,
  ignore: `
    export function fake() {
      function fetch(_url: string) {}
      const model = { publish(_key: string) {} };
      model.publish("local");
      return fetch("/local");
    }
  `,
  launcher: `
    import { LauncherSocket } from "../../envoy-client/src/launcher-client";
    export function stop(socket: LauncherSocket) { return socket.send({ kind: "stop" }); }
  `,
  process: `
    import { resolve } from "node:path";
    export function prepare(cwd: string) {
      const executable = resolve(cwd, "bin", "legion");
      return Bun.spawn([executable, "workspace-init"], { stdin: "pipe", stdout: "pipe" });
    }
    export function unrelated() { return Bun.spawn(["git", "status"]); }
  `,
  bus: `
    import type { JetStreamClient } from "@nats-io/jetstream";
    import type { KV, Kvm } from "@nats-io/kv";
    export function put(js: JetStreamClient, kv: Kvm, id: string) {
      js.publish("events." + id);
      const bucket = kv.open("records");
      bucket.put("row." + id);
      bucket.get("row." + id);
      bucket.watch({ key: "row.>" });
    }
    export function unknownBucket(bucket: KV, id: string) { bucket.get("row." + id); }
  `,
  delivery: `
    import type { NatsConnection } from "@nats-io/nats-core";
    interface Delivery { readonly subject: string }
    function delivery(session: string): Delivery { return { subject: "delivery.session." + session }; }
    export function open(nc: NatsConnection, owner: { readonly delivery: Delivery }) {
      const sub = nc.subscribe(owner.delivery.subject);
      read(sub);
    }
    async function read(sub: AsyncIterable<unknown>) { for await (const msg of sub) void msg; }
    export function start(nc: NatsConnection, session: string) { open(nc, { delivery: delivery(session) }); }
  `,
  forwarding: `
    import type { NatsConnection } from "@nats-io/nats-core";
    class Inbox {
      constructor(nc: NatsConnection, filter: string) { nc.subscribe(filter); }
    }
    function publish(nc: NatsConnection, subject: string) { nc.publish(subject); }
    function forward(nc: NatsConnection, subject: string) { publish(nc, subject); }
    export function setup(nc: NatsConnection, session: string) {
      forward(nc, "updates." + session + ".data");
      new Inbox(nc, "updates." + session + ".>");
    }
  `,
  child: `
    import { execFile } from "node:child_process";
    import { promisify } from "node:util";
    const run = promisify(execFile);
    function workspace(env: Record<string, string>, args: string[]) {
      return run(env["LEGION_CODEX_LEGION_BINARY"], args);
    }
    export function open(env: Record<string, string>) {
      return workspace(env, ["working-copy", "--branch", "test"]);
    }
  `,
  oauth: `
    import { Configuration, genericGrantRequest, initiateDeviceAuthorization } from "openid-client";
    function config(issuer: string) {
      return new Configuration({ issuer, token_endpoint: issuer + "/oauth/token", device_authorization_endpoint: issuer + "/oauth/device" });
    }
    export function trade(broker: string) {
      const settings = config(broker);
      initiateDeviceAuthorization(settings);
      return genericGrantRequest(settings);
    }
  `,
  forwardHttp: `
    const identity = "/metadata/exchange";
    function read(url: string) { return fetch(url); }
    function forward(url: string) { return fetch(url); }
    export function run(origin: string, nextUrl: string) {
      read(origin + identity);
      forward(origin + identity);
      forward(nextUrl);
    }
    function escaped(url: string) { return fetch(url); }
    export const later = escaped;
    escaped(identity);
    function makeUrl(parts: string[]) { return "/" + parts.join("/"); }
    function form(parts: string[]) {
      const url = makeUrl(parts);
      return fetch(url, { method: "POST" });
    }
    function upload(parts: string[]) { return form(parts); }
    export function submit(id: string) { return upload(["api", "issues", id, "artifacts"]); }
  `,
  escaping: `
    const encoded = (id: string) => encodeURIComponent(id);
    export function read(origin: string, id: string, version: number, raw: boolean) {
      fetch(\`\${origin}/interests/\${id}?search=\${id}\`);
      fetch(\`\${origin}/roles/\${encoded(id)}?search=\${id}\`);
      fetch(\`\${origin}/files/\${String(version)}?search=\${id}\`);
      fetch(raw ? \`/direct/\${id}\` : \`/safe/\${encoded(id)}\`);
      fetch(raw ? \`/same/\${encoded(id)}\` : \`/same/\${id}\`);
    }
    export function custom(id: string) {
      const encodeURIComponent = (input: string) => input.toLowerCase();
      return fetch(\`/custom/\${encodeURIComponent(id)}\`);
    }
  `,
  relay: `
    const relayUrl = (origin: string, session: string) => origin + "/v1/sessions/" + encodeURIComponent(session) + "/relay";
    export class Relay {
      #waiters: (() => void)[] = [];
      #connect(origin: string, session: string) {
        let socket: WebSocket;
        socket = new WebSocket(relayUrl(origin, session).replace(/^http/, "ws"));
        socket.addEventListener("message", () => {});
        socket.addEventListener("open", () => { for (const waiter of this.#waiters.splice(0)) waiter(); });
      }
      opened(): Promise<void> { return new Promise((resolve) => { this.#waiters.push(resolve); }); }
      start(origin: string, session: string) { this.#connect(origin, session); }
    }
    export async function connectRelay(origin: string, session: string) {
      const relay = new Relay();
      relay.start(origin, session);
      await relay.opened();
      return relay;
    }
  `,
  shared: `
    export function createClient(baseUrl: string, fetchFn: typeof fetch = fetch) {
      const call = async (method: "GET" | "POST", path: string, query = "") =>
        fetchFn(\`\${baseUrl}\${path}\${query}\`, { method, headers: { Accept: "application/json" } });
      const read = (method: "GET" | "POST", path: string, query = "") => call(method, path, query);
      const post = (path: string) => read("POST", path);
      return {
        state: () => read("GET", "/v1/state"),
        record: (id: string) => read("GET", \`/v1/records/\${encodeURIComponent(id)}\`, "?full=1"),
        health: () => call("GET", "/healthz"),
        pause: () => post("/v1/pause"),
        resume: () => post("/v1/resume"),
      };
    }
    export function dial(baseUrl: string, path: string) { return createClient(baseUrl).health() && fetch(baseUrl + path, { method: "PUT" }); }
    export function both(baseUrl: string) { return dial(baseUrl, "/v1/dial"); }
  `,
  branch: `
    function sendSigned(path: string, signed: boolean) {
      if (signed) {
        return fetch(path, { method: "POST" });
      } else {
        return fetch(path);
      }
    }
    export function signedPost() { return sendSigned("/v1/signed", true); }
    export function plainGet() { return sendSigned("/v1/plain", false); }
  `,
  method: `
    import { createEnvoyClient } from "../../envoy-client/src/transport";
    import { createLegionDaemonClient } from "../../pi-shared/src/daemon-client";
    declare function savedOptions(): RequestInit;
    export function bare() { return fetch("https://api.example.test/v1/bare"); }
    export function headersOnly() { return fetch("https://api.example.test/v1/headers", { headers: { accept: "json" } }); }
    export function posted() { return fetch("https://api.example.test/v1/posted", { method: "POST" }); }
    export function unread() { return fetch("https://api.example.test/v1/unread", savedOptions()); }
    export function spread() { return fetch("https://api.example.test/v1/spread", { ...savedOptions(), headers: {} }); }
    export function replaced() { return fetch("https://api.example.test/v1/replaced", { method: "PUT", ...savedOptions() }); }
    export function mixed(flag: boolean) { return fetch("https://api.example.test/v1/mixed", flag ? { method: "POST" } : savedOptions()); }
    const listener = createEnvoyClient();
    export function listenerPlain() { return listener.request("plain", "/v1/listener/plain", {}); }
    export function listenerUnread() { return listener.request("unread", "/v1/listener/unread", savedOptions()); }
    export function daemonLower() { return createLegionDaemonClient().read("get", "/v1/daemon/lower"); }
    export function daemonNone() { return createLegionDaemonClient().read(undefined as unknown as string, "/v1/daemon/none"); }
    export function chosen(flag: boolean) { return fetch("https://api.example.test/v1/chosen", { ...(flag ? { method: "PATCH" } : { method: "DELETE" }), headers: {} }); }
    export function optionalSignal(signal?: AbortSignal) { return fetch("https://api.example.test/v1/signal", { ...(signal === undefined ? {} : { signal }) }); }
    export function keptOrReplaced(flag: boolean) { return fetch("https://api.example.test/v1/kept", { method: "PUT", ...(flag ? { method: "POST" } : {}) }); }
    export function memberOfOpen() { const options = { ...savedOptions(), headers: {} }; return fetch("https://api.example.test/v1/member", { method: options.method }); }
    export function spreadOfOpen() { const base = { ...savedOptions() }; return fetch("https://api.example.test/v1/again", { ...base, headers: {} }); }
    export function methodUndefined() { return fetch("https://api.example.test/v1/undefined-method", { method: undefined }); }
    export function optionsUndefined() { return fetch("https://api.example.test/v1/undefined-options", undefined); }
    export function destructuredDefault() { const { method = "POST" } = savedOptions(); return fetch("https://api.example.test/v1/default", { method }); }
    declare function issueOwner(): { kind: "issue" };
    export function typedMember() { return fetch(\`https://api.example.test/v1/\${issueOwner().kind}\`); }
    export function andSpread(probe: boolean) { return fetch("https://api.example.test/v1/and", { ...(probe && { headers: { probe: "1" } }) }); }
    export function andSpreadMethod(probe: boolean) { return fetch("https://api.example.test/v1/and-method", { method: "PUT", ...(probe && { method: "POST" }) }); }
  `,
  runtimeOnly: `
    function relay(url: string) { return fetch(url); }
    export function relayAll(first: string, second: string) { relay(first); relay(second); }
  `,
};
const rows = (() => {
  const files = Object.entries(sources).map(([key, text]) => [plugin + "/" + key + ".ts", text]);
  files.push([
    "packages/contracts/src/routes.generated.ts",
    `const api = "/api/v2";
     export const routes = { write: { tag: "Issues", path: (id: string) => \`\${api}/issues/\${id}\`, method: "PATCH" } } as const;
     const prefix = "envoy.pr.";
     export function topic(id: string) { return prefix + id + ".checks"; }`,
  ]);
  files.push([
    "packages/envoy-client/src/transport.ts",
    `export function createEnvoyClient() {
       return { request(_name: string, path: string, init: RequestInit) { return fetch("http://listener.test" + path, init); } };
     }`,
  ]);
  files.push([
    "packages/pi-shared/src/daemon-client.ts",
    `export function createLegionDaemonClient() {
       return { read(method: string, path: string) { return fetch("http://daemon.test" + path, { method }); } };
     }`,
  ]);
  files.push([
    "packages/envoy-client/src/launcher-client.ts",
    `export class LauncherSocket { send(_request: Record<string, unknown>) { return Promise.resolve({}); } }`,
  ]);
  const dispatchFile = "packages/envoy-client/src/dispatch-http.ts";
  files.push([
    dispatchFile,
    `
    const UNKEYED_REQUESTS = { action: { method: "POST" }, PUT: {} } as const;
    export class DispatchClient {
      #base = process.env.BASE!;
      #json(request: keyof typeof UNKEYED_REQUESTS, _path: string[]) {
        return UNKEYED_REQUESTS[request].method;
      }
      #url(path: string[]) {
        const url = new URL(path.map((part) => encodeURIComponent(part)).join("/"), \`\${this.#base}/\`);
        return url.toString();
      }
      #received(url: string) { return fetch(url); }
      upload(id: string) { return this.#received(this.#url(["v1", "receipts", id])); }
      proxyReceipt(url: string) { return this.#received(url); }
      readRoute(path: string) { return fetch(path); }
      sendRoute(method: string, path: string) { return fetch(path, { method }); }
      act(id: string, issue: boolean) {
        const tail = issue ? ["issues", id] : ["projects", id];
        return this.#json("action", ["api", ...tail]);
      }
      // A request whose entry in the table sets no method: the method is not read, not its name.
      quiet(id: string) { return this.#json("PUT", ["api", "quiet", id]); }
    }
  `,
  ]);
  files.push([
    "packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fissues%2F%7Bid%7D.json",
    JSON.stringify({ post: { tags: ["Issue operations"] } }),
  ]);
  const brokerFile = "packages/cipher-client/src/broker-login.ts";
  files.push([
    brokerFile,
    `
    import { Configuration, customFetch, genericGrantRequest, initiateDeviceAuthorization } from "openid-client";
    const TOKEN_PATH = "/v1/oauth/token";
    const DEVICE_PATH = "/v1/oauth/device_authorization";
    function requestInit(options: { method: string; body?: string }, signal: AbortSignal) {
      return { method: options.method, body: options.body, signal };
    }
    export async function sendProved(fetchImpl: typeof fetch, url: string, options: { method: string; body?: string }) {
      const send = async () => fetchImpl(url, requestInit(options, AbortSignal.timeout(1000)));
      return await send();
    }
    function configuration(brokerUrl: string, fetchImpl: typeof fetch, proved?: { key: string }) {
      const config = new Configuration({ issuer: brokerUrl, token_endpoint: brokerUrl + TOKEN_PATH, device_authorization_endpoint: brokerUrl + DEVICE_PATH });
      config[customFetch] = (url, options) => proved === undefined
        ? fetchImpl(url, requestInit(options, AbortSignal.timeout(1000)))
        : sendProved(fetchImpl, url, options);
      return config;
    }
    export async function login(brokerUrl: string) {
      const config = configuration(brokerUrl, fetch);
      return await initiateDeviceAuthorization(config);
    }
    export async function poll(brokerUrl: string) {
      const config = configuration(brokerUrl, fetch, { key: "k" });
      return await genericGrantRequest(config);
    }
    export function exchange(brokerUrl: string) {
      const endpoint = brokerUrl + TOKEN_PATH;
      const config = new Configuration({ issuer: brokerUrl, token_endpoint: endpoint });
      config[customFetch] = (url, options) => sendProved(fetch, url, options);
      return genericGrantRequest(config);
    }
    export function discovered(metadata: Record<string, string>) {
      const config = new Configuration(metadata);
      config[customFetch] = (url, options) => fetch(url, { method: options.method });
      return genericGrantRequest(config);
    }`,
  ]);
  const lifecycleFile = "packages/claude-envoy/src/legion/codex-phase-lifecycle.ts";
  files.push([
    lifecycleFile,
    `
    import { createInterface } from "node:readline";
    export async function runCodexPhaseLifecycle() {
      const events = createInterface({ input: process.stdin, crlfDelay: Infinity });
      process.stdout.write("ready\\n");
      for await (const line of events) {
        switch (JSON.parse(line).event) { case "probe": break; }
        process.stdout.write("handled\\n");
      }
      process.stderr.write("log\\n");
    }`,
  ]);
  const modFile = "packages/claude-envoy/src/mod-link.ts";
  files.push([
    modFile,
    `
    import { createServer, request as httpRequest } from "node:http";
    function probe(socketPath: string) {
      const req = httpRequest({ socketPath, path: "/healthz", method: "GET" });
      req.end();
    }
    export function open(socketPath: string) {
      const serve = (_incoming: unknown, _response: unknown) => {};
      const server = createServer((incoming, response) => serve(incoming, response));
      server.listen(socketPath);
      probe(socketPath);
    }`,
  ]);
  const settingsFile = "packages/envoy-client/src/dispatch-commands/config.ts";
  files.push([
    settingsFile,
    `
    import { DISPATCH_SETTINGS, dispatchSettingWriteMethods, type DispatchSetting } from "@legion/contracts";
    import type { DispatchClient } from "../dispatch-http";
    function route(path: string, project?: string, repo?: string) {
      let result = \`/prefix\${path}\`.replace("{key}", encodeURIComponent(project ?? ""));
      if (repo !== undefined) {
        const parts = repo.split("/");
        result = result.replace("{owner}", encodeURIComponent(parts[0])).replace("{repo}", encodeURIComponent(parts[1]));
      }
      return result;
    }
    function readSetting(client: DispatchClient, setting: DispatchSetting, project?: string, read = (path: string) => client.readRoute(path)) {
      return read(route(setting.read, project));
    }
    export function configCommand(client: DispatchClient, action: string, name: string, value: string, project?: string) {
      if (action === "list") {
        const entries = Object.entries(DISPATCH_SETTINGS);
        const readRoute = (path: string) => { return client.readRoute(path); };
        return entries.map(([, setting]) => readSetting(client, setting, project, readRoute));
      }
      const setting: DispatchSetting = DISPATCH_SETTINGS[name as keyof typeof DISPATCH_SETTINGS];
      if (action === "get") return readSetting(client, setting, project);
      if (setting.shape === "readonly") throw new Error("readonly");
      let method = action === "unset" && dispatchSettingWriteMethods(setting).includes("DELETE") ? "DELETE" : "PUT";
      if (setting.shape === "boolean" && value === "false") method = "DELETE";
      let path = route(setting.write, project, name);
      if (method === "DELETE") path += "?session=1";
      return client.sendRoute(method, path);
    }`,
  ]);
  files.push([
    "packages/contracts/src/dispatch-api-core.ts",
    `
    export type DispatchSetting = typeof DISPATCH_SETTINGS[keyof typeof DISPATCH_SETTINGS];
    export const DISPATCH_SETTINGS = {
      fixed: { read: "/settings", write: "/settings", shape: "string" },
      immutable: { read: "/settings", shape: "readonly" },
      enabled: { read: "/projects/{key}/enabled", write: "/projects/{key}/enabled", shape: "boolean" },
      source: { read: "/projects/{key}/sources", write: "/projects/{key}/sources/{owner}/{repo}", shape: "source" },
    } as const;
    export function dispatchSettingWriteMethods(setting: DispatchSetting): readonly string[] {
      if (setting.shape === "readonly") return [];
      if (setting.shape === "source") return ["PUT", "DELETE"];
      return ["PUT"];
    }`,
  ]);
  const deps = {
    "@nats-io/nats-core": `export interface Msg { respond(): boolean; reply?: string }
      export interface NatsConnection {
        publish(subject: string): void;
        subscribe(subject: string, options?: { callback: (error: unknown, message: Msg) => void }): AsyncIterable<Msg>;
        request(subject: string): Promise<Msg>;
      }`,
    "@nats-io/jetstream": `export interface JetStreamClient { publish(subject: string): Promise<void> }`,
    "@nats-io/transport-node": `import type { NatsConnection } from "@nats-io/nats-core";
      export interface ConnectionOptions { servers?: string }
      export declare function connect(options?: ConnectionOptions): Promise<NatsConnection>;`,
    "@nats-io/kv": `export interface Kvm { open(bucket: string): KV }
      export interface KV { put(key: string): Promise<void>; get(key: string): Promise<void>; watch(opts: { key: string }): void }`,
    "openid-client": `export declare const customFetch: unique symbol;
      export interface CustomFetchOptions { method: string; body?: string }
      export type CustomFetch = (url: string, options: CustomFetchOptions) => Promise<Response>;
      export class Configuration { constructor(server: Record<string, string>); [customFetch]?: CustomFetch }
      export function genericGrantRequest(config: Configuration): Promise<unknown>;
      export function initiateDeviceAuthorization(config: Configuration): Promise<unknown>;`,
    "@tanstack/query-core": `declare class Query { fetch(options?: unknown): Promise<unknown> }
      export { Query as Q };`,
  };
  for (const [name, text] of Object.entries(deps))
    files.push([`node_modules/${name}/index.d.ts`, text]);
  const scoped: [string, string][] = [
    [
      "packages/dispatch/web/src/api/ping.ts",
      `export function ping() { return fetch("/api/v1/ping"); }`,
    ],
    [
      "plugins/pi-dispatch/src/plugin.ts",
      `export function plugin() { return fetch("/api/v1/plugin"); }`,
    ],
    [
      "packages/dispatch/web/scripts/build.ts",
      `export function built() { return fetch("/api/v1/built"); }`,
    ],
    [
      "packages/dispatch/web/src/api/client.ts",
      `
      type Fetcher = (input: string, init?: RequestInit) => Promise<Response>;
      function pathSegment(value: string): string { return encodeURIComponent(value); }
      export function routeUrl(pattern: string, params: object, query?: object): string {
        const values = new Map(Object.entries(params));
        const path = pattern.replace(/\\{([^}]+)\\}/gu, (_whole, name: string) => {
          const value = values.get(name);
          if (value === undefined) throw new Error(pattern + " has no value for " + name);
          values.delete(name);
          return pathSegment(String(value));
        });
        return query === undefined ? path : path + "?" + new URLSearchParams(Object.entries(query)).toString();
      }
      export interface WriteRequest { method: string; path: string; body?: unknown }
      export function writeRequest(verb: "post" | "put", pattern: string, params: object, body?: unknown): WriteRequest {
        return { ...(body === undefined ? {} : { body }), method: verb.toUpperCase(), path: routeUrl(pattern, params) };
      }
      export function issuePutRequest(key: string) { return writeRequest("put", "/api/v1/issues/{key}", { key }); }
      export class WebClient {
        constructor(private readonly fetchImpl: Fetcher) {}
        private answered(path: string, init: RequestInit) { return this.fetchImpl(path, { credentials: "same-origin", ...init }); }
        private exchange(path: string, init: RequestInit) { return this.answered(path, init); }
        private json(path: string, init: RequestInit = {}) { return this.exchange(path, init); }
        private read(pattern: string, params: object, query?: object, init: RequestInit = {}) { return this.json(routeUrl(pattern, params, query), init); }
        send(request: WriteRequest) { const { body, method, path } = request; return this.exchange(path, { method, body: JSON.stringify(body) }); }
        private post(pattern: string, params: object, body: unknown) { return this.send(writeRequest("post", pattern, params, body)); }
        listProjects() { return this.read("/api/v1/projects", {}); }
        getIssue(key: string) { return this.read("/api/v1/issues/{key}", { key }, { view: "all" }); }
        createIssue(body: unknown) { return this.post("/api/v1/issues", {}, body); }
      }
      export function createClient(fetchImpl?: Fetcher) {
        return fetchImpl === undefined ? new WebClient((...args) => Promise.resolve().then(() => fetch(...args))) : new WebClient(fetchImpl);
      }
      export const api = createClient();
    `,
    ],
    [
      "packages/dispatch/web/src/api/refetch.ts",
      `
      import type { Q } from "@tanstack/query-core";
      export function refetch(query: Q) { return query.fetch(undefined); }
    `,
    ],
    [
      "packages/dispatch/web/src/features/write.ts",
      `
      import { api, issuePutRequest } from "../api/client";
      export function save(key: string) { return api.send(issuePutRequest(key)); }
    `,
    ],
    [
      "packages/dispatch/web/src/api/relay.ts",
      `
      type Fetcher = (input: string, init?: RequestInit) => Promise<Response>;
      export class Relay {
        constructor(private readonly fetchImpl: Fetcher) {}
        go(path: string) { return this.fetchImpl(path); }
      }
      interface Goer { go(path: string): Promise<Response> }
      const relay = new Relay((...args) => fetch(...args));
      const goer: Goer = relay;
      export function hidden() { return goer.go("/api/v1/hidden"); }
      export function seen() { return relay.go("/api/v1/seen"); }
      export class Horn {
        constructor(private readonly fetchImpl: Fetcher) {}
        blow(path: string) { return this.fetchImpl(path); }
      }
      const horn = new Horn((...args) => fetch(...args));
      const { blow } = horn;
      export function blown() { blow.call(horn, "/api/v1/blown"); return horn.blow("/api/v1/horn"); }
    `,
    ],
    [
      "packages/dispatch/web/src/features/sends.ts",
      `
      export function firstAwaits(items: readonly { send: { awaits: boolean } }[]) {
        const sends = [];
        for (const item of items) sends.push(item);
        return sends[0]?.send.awaits;
      }
    `,
    ],
  ];
  files.push(...scoped);
  for (const [file, text] of files) {
    const path = join(root, file);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, text);
  }
  const sourceFiles = [
    ...Object.keys(sources).map((key) => plugin + "/" + key + ".ts"),
    dispatchFile,
    lifecycleFile,
    modFile,
    settingsFile,
    brokerFile,
    ...scoped.map(([file]) => file),
  ];
  const program = ts.createProgram(
    sourceFiles.map((file) => join(root, file)),
    {
      baseUrl: root,
      paths: {
        "@legion/contracts/routes": ["packages/contracts/src/routes.generated.ts"],
        "@legion/contracts": ["packages/contracts/src/dispatch-api-core.ts"],
      },
      module: ts.ModuleKind.Preserve,
      target: ts.ScriptTarget.ES2024,
      typeRoots: [new URL("./node_modules/@types", import.meta.url).pathname],
      types: ["bun"],
      ...checks,
    }
  );
  return analyze(program, root);
})();

afterAll(() => console.log(`Fixture source: ${root}`));

function at(file: keyof typeof sources) {
  return rows.filter((row) => row.from[0].file === `${plugin}/${file}.ts`);
}

function web(file: string) {
  return rows.filter((row) => row.from[0].file === `packages/dispatch/web/src/${file}`);
}

test("a request with no method in its options is a GET; a method the generator does not read stays open, with the reason", () => {
  const shown = (list: typeof rows) =>
    list.map((row) => [
      row.from[0].symbol,
      row.name,
      ...row.via.map((via) => [
        via.name,
        via.open,
        via.how.match(/no request options are given|the request options set no method/)?.[0],
      ]),
    ]);
  const missing = "request method is not read";
  expect(shown(at("method"))).toEqual([
    ["bare", "GET /v1/bare", ["GET /v1/bare", undefined, "no request options are given"]],
    [
      "headersOnly",
      "GET /v1/headers",
      ["GET /v1/headers", undefined, "the request options set no method"],
    ],
    ["posted", "POST /v1/posted", ["POST /v1/posted", undefined, undefined]],
    ["unread", "(runtime method)", ["", `${missing}: savedOptions()`, undefined]],
    ["spread", "(runtime method)", ["", `${missing}: spread of savedOptions()`, undefined]],
    ["replaced", "(runtime method)", ["", `${missing}: spread of savedOptions()`, undefined]],
    [
      "mixed",
      "POST /v1/mixed",
      ["POST /v1/mixed", undefined, undefined],
      ["", `${missing}: savedOptions()`, undefined],
    ],
    [
      "listenerPlain",
      "GET /v1/listener/plain",
      ["GET /v1/listener/plain", undefined, "the request options set no method"],
    ],
    ["listenerUnread", "(runtime method)", ["", `${missing}: savedOptions()`, undefined]],
    [
      "daemonLower",
      "(runtime method)",
      ["", `${missing}: it evaluates to "get", which is not an HTTP method`, undefined],
    ],
    [
      "daemonNone",
      "(runtime method)",
      ["", `${missing}: it evaluates to undefined, which is not an HTTP method`, undefined],
    ],
    [
      "chosen",
      "PATCH /v1/chosen",
      ["PATCH /v1/chosen", undefined, undefined],
      ["DELETE /v1/chosen", undefined, undefined],
    ],
    [
      "optionalSignal",
      "GET /v1/signal",
      ["GET /v1/signal", undefined, "the request options set no method"],
    ],
    [
      "keptOrReplaced",
      "POST /v1/kept",
      ["POST /v1/kept", undefined, undefined],
      ["PUT /v1/kept", undefined, undefined],
    ],
    ["memberOfOpen", "(runtime method)", ["", `${missing}: spread of savedOptions()`, undefined]],
    ["spreadOfOpen", "(runtime method)", ["", `${missing}: spread of savedOptions()`, undefined]],
    [
      "methodUndefined",
      "(runtime method)",
      [
        "",
        `${missing}: the request options' method key evaluates to undefined, which the generator cannot tell from a value it does not read`,
        undefined,
      ],
    ],
    [
      "optionsUndefined",
      "(runtime method)",
      [
        "",
        `${missing}: the request options evaluate to undefined, not to an object this evaluation knows`,
        undefined,
      ],
    ],
    ["destructuredDefault", "(runtime method)", ["", `${missing}: savedOptions()`, undefined]],
    ["typedMember", "GET /v1/issue", ["GET /v1/issue", undefined, "no request options are given"]],
    ["andSpread", "GET /v1/and", ["GET /v1/and", undefined, "the request options set no method"]],
    [
      "andSpreadMethod",
      "PUT /v1/and-method",
      ["PUT /v1/and-method", undefined, undefined],
      ["POST /v1/and-method", undefined, undefined],
    ],
  ]);
  expect(shown(rows.filter((row) => row.from[0].symbol === "DispatchClient.quiet"))).toEqual([
    [
      "DispatchClient.quiet",
      "(runtime method)",
      ["", `${missing}: the method of PUT in UNKEYED_REQUESTS is not read`, undefined],
    ],
  ]);
});

test("the web app's requests: one row per call that fixes the method and route, sent to Dispatch", () => {
  expect(
    web("api/client.ts").map((row) => [
      row.from[0].symbol,
      row.name,
      row.via[0].store,
      row.via[0].open,
    ])
  ).toEqual([
    ["WebClient.listProjects", "GET /api/v1/projects", "dispatch", undefined],
    ["WebClient.getIssue", "GET /api/v1/issues/{x}", "dispatch", undefined],
    ["WebClient.createIssue", "POST /api/v1/issues", "dispatch", undefined],
  ]);
  expect(
    web("features/write.ts").map((row) => [row.from[0].symbol, row.name, row.via[0].store])
  ).toEqual([["save", "PUT /api/v1/issues/{x}", "dispatch"]]);
  expect(web("api/client.ts")[1].via[0].how).toContain(
    "goes to the dispatch program that serves the app"
  );
  expect(web("api/client.ts")[1].via[0].escaped).toBeUndefined();
});

test("a library's own method named fetch, of a class its module declares, is not the runtime's fetch", () => {
  expect(web("api/refetch.ts")).toEqual([]);
});

test("a forwarder's own fetch makes no row: each call through the forwarder is one", () => {
  expect(
    rows.filter(
      (row) =>
        ["api/client.ts", "api/relay.ts"].some(
          (file) => row.from[0].file === `packages/dispatch/web/src/${file}`
        ) && row.call === "fetch"
    )
  ).toEqual([]);
});

test("a public method that an interface type can call, or that is destructured, keeps its route open", () => {
  expect(web("api/relay.ts").map((row) => [row.from[0].symbol, row.name, row.via[0].open])).toEqual(
    [
      ["Relay.go", "(runtime path)", "request path is supplied at runtime by parameter path"],
      ["Horn.blow", "(runtime path)", "request path is supplied at runtime by parameter path"],
    ]
  );
});

test("typed template parameters become route segments and keep the direct caller", () => {
  expect(at("route")).toEqual([
    expect.objectContaining({
      from: [
        expect.objectContaining({
          symbol: "read",
          callers: [expect.objectContaining({ symbol: "outer", line: 5 })],
        }),
      ],
      to: { open: "server end is in the Go generator" },
      via: [
        expect.objectContaining({
          name: "GET /api/v2/issues/{x}/versions/{x}",
          pattern: true,
          waits: true,
        }),
      ],
    }),
  ]);
});

test("uses method, route and tag from an imported generated contract", () => {
  expect(at("contract")).toEqual([
    expect.objectContaining({
      via: [expect.objectContaining({ name: "PATCH /api/v2/issues/{x}", group: "Issues" })],
    }),
  ]);
});

test("resolves aliased WebSocket through the relay URL builder", () => {
  expect(at("socket")).toEqual([
    expect.objectContaining({
      via: [
        expect.objectContaining({
          medium: "websocket",
          name: "GET /v1/sessions/{x}/relay",
          pattern: true,
        }),
      ],
    }),
  ]);
});

test("a NATS connection is a call of the client package's connect, direct or through its type, to thing:nats", () => {
  const rows = at("connect");
  expect(
    rows.map((row) => [
      row.from[0].symbol,
      row.kind,
      row.name,
      row.to,
      row.call,
      row.via[0].role,
      row.via[0].waits ?? false,
    ])
  ).toEqual([
    [
      "direct",
      "nats",
      "NATS connection",
      { thing: "nats" },
      "@nats-io/transport-node.connect",
      "call",
      true,
    ],
    [
      "dialed",
      "nats",
      "NATS connection",
      { thing: "nats" },
      "@nats-io/transport-node.connect",
      "call",
      true,
    ],
    [
      "bounded",
      "nats",
      "NATS connection",
      { thing: "nats" },
      "@nats-io/nats-core.NatsConnection dial",
      "call",
      false,
    ],
  ]);
  expect(rows[1].via[0].how).toContain("called as dial, a value of its type");
});

test("joins NATS publish and request from an imported pattern to the TypeScript callback", () => {
  const data = at("nats");
  for (const [role, waits] of [
    ["publish", undefined],
    ["request", true],
  ] as const) {
    const row = data.find((r) => r.via[0].role === role);
    expect(row?.via[0]).toMatchObject({ medium: "nats", name: "envoy.pr.*.checks", pattern: true });
    expect(row?.via[0].waits).toBe(waits);
    expect(row?.to).toEqual([
      expect.objectContaining({ expr: "(_error, message) => message.respond()" }),
    ]);
  }
  expect(data.find((r) => r.via[0].role === "reply")?.via[0].open).toContain("reply");
  expect(data.find((r) => r.via[0].role === "subscribe")?.via[0].pattern).toBe(true);
});

test("keeps a runtime URL open with the value that supplies it", () => {
  expect(at("open").map((row) => row.via[0].open)).toEqual([
    "request path is supplied at runtime by parameter url",
    "request path is supplied at runtime by environment variable ENDPOINT",
  ]);
});

test("ignores shadowed fetch and unrelated publish methods", () => {
  expect(at("ignore")).toEqual([]);
});

test("uses the launcher wire kind for a stream request", () => {
  expect(at("launcher")).toEqual([
    expect.objectContaining({
      via: [expect.objectContaining({ medium: "stream", name: "stop", role: "send", waits: true })],
    }),
  ]);
});

test("identifies a Legion child command while omitting unrelated executables", () => {
  expect(at("process")).toEqual([
    expect.objectContaining({
      via: [
        expect.objectContaining({
          medium: "process",
          name: "legion workspace-init",
          role: "start",
        }),
      ],
    }),
  ]);
});

test("distinguishes JetStream publication from key-value operations and resolves the bucket", () => {
  expect(at("bus").map((row) => row.via[0])).toEqual([
    expect.objectContaining({ medium: "jetstream", role: "publish", name: "events.>" }),
    expect.objectContaining({ medium: "nats-kv", role: "write", store: "records", name: "row.>" }),
    expect.objectContaining({ medium: "nats-kv", role: "read", store: "records", name: "row.>" }),
    expect.objectContaining({ medium: "nats-kv", role: "watch", store: "records", name: "row.>" }),
    expect.objectContaining({ medium: "nats-kv", role: "read", name: "row.>" }),
  ]);
});

test("reads Dispatch request modes and route alternatives from code and operation tags from OpenAPI", () => {
  const dispatch = rows.filter((row) => row.from[0].symbol === "DispatchClient.act");
  expect(dispatch).toEqual([
    expect.objectContaining({
      via: [
        expect.objectContaining({
          name: "POST /api/issues/{x}",
          group: "Issue operations",
          store: "dispatch",
        }),
        expect.objectContaining({ name: "POST /api/projects/{x}", store: "dispatch" }),
      ],
    }),
  ]);
});

test("resolves a Dispatch URL builder at the receipt helper's call site", () => {
  expect(rows.filter((row) => row.from[0].symbol === "DispatchClient.upload")).toEqual([
    expect.objectContaining({ via: [expect.objectContaining({ name: "GET /v1/receipts/{x}" })] }),
  ]);
});

test("resolves a returned delivery subject and finds its forwarded async reader", () => {
  expect(at("delivery")).toEqual([
    expect.objectContaining({
      via: [expect.objectContaining({ name: "delivery.session.>", role: "subscribe" })],
      to: [expect.objectContaining({ symbol: "read" })],
    }),
  ]);
  expect(at("delivery")[0].via[0].how).toMatch(
    /; value is not proved to hold no dot, so from the token "\{value\}" on the subject is one or more tokens \(>\)$/
  );
});

test("recovers the subject through direct forwards, including constructor parameters", () => {
  expect(at("forwarding").map((row) => row.via[0])).toEqual([
    expect.objectContaining({ name: "updates.*.>", role: "subscribe" }),
    expect.objectContaining({ name: "updates.*.data", role: "publish" }),
  ]);
  for (const row of at("forwarding")) {
    expect(row.via[0].how).toMatch(
      /; value is taken as one token \(\*\): the code puts it in the token "\{value\}", and does not prove that it holds no dot$/
    );
    expect(row.via[0].how).not.toContain("one or more tokens");
  }
});

test("resolves subcommands passed to the runtime's promisified Legion launch", () => {
  expect(at("child")).toEqual([
    expect.objectContaining({
      via: [expect.objectContaining({ name: "legion working-copy", medium: "process" })],
    }),
  ]);
});

test("anchors lifecycle input at the read loop and both stdout receipts at their writes", () => {
  const lifecycle = rows.filter((row) => row.from[0].symbol === "runCodexPhaseLifecycle");
  expect(lifecycle.map((row) => [row.via[0].role, row.via[0].name])).toEqual([
    ["send", "ready"],
    ["receive", "probe"],
    ["send", "handled"],
  ]);
  expect(lifecycle[0].from[0].expr).toBe('process.stdout.write("ready\\n")');
  expect(lifecycle[1].from[0].expr).toStartWith("for await (const line of events)");
  expect(lifecycle[2].from[0].expr).toBe('process.stdout.write("handled\\n")');
});

test("reports the missing Go stream peer for each lifecycle send or receive", () => {
  const lifecycle = rows.filter((row) => row.from[0].symbol === "runCodexPhaseLifecycle");
  const peers = Object.fromEntries(lifecycle.map((row) => [row.via[0].name, row.to]));
  expect(peers).toEqual({
    ready: {
      open: expect.stringMatching(/Go stream row missing.*startCodexLifecycle.*ready.*io.ReadFull/),
    },
    probe: {
      open: expect.stringMatching(/Go stream row missing.*startRoleOutput.*encoder.Encode/),
    },
    handled: {
      open: expect.stringMatching(
        /Go stream row missing.*codexRoleInput.Write.*handled.*io.ReadFull/
      ),
    },
  });
});

test("reads the token and device authorization paths from the OpenID client configuration", () => {
  expect(at("oauth").map((row) => row.via[0])).toEqual([
    expect.objectContaining({ name: "POST /oauth/device", medium: "http" }),
    expect.objectContaining({ name: "POST /oauth/token", medium: "http" }),
  ]);
});

test("records a Unix health probe at the send and connects it to the TypeScript listener", () => {
  const probes = rows.filter((row) => row.from[0].symbol === "probe");
  expect(probes).toEqual([
    expect.objectContaining({
      from: [expect.objectContaining({ expr: "req.end()" })],
      to: [expect.objectContaining({ symbol: "serve" })],
      via: [
        expect.objectContaining({
          name: "GET /healthz",
          medium: "http",
          store: "unix:resolveModSocketPath",
        }),
      ],
    }),
  ]);
  expect(probes[0].via[0].waits).toBeUndefined();
});

test("an unresolved Dispatch fetch uses the Dispatch store without a filename group", () => {
  const raw = rows.find((row) => row.from[0].symbol === "DispatchClient.#received")!;
  expect(raw.via[0].store).toBe("dispatch");
  expect(raw.via[0].group).toBeUndefined();
});

test("resolves both Dispatch settings readers through the imported table and callback path builder", () => {
  const readers = rows.filter(
    (row) =>
      row.from[0].file.endsWith("dispatch-commands/config.ts") && row.call.includes(".readRoute")
  );
  expect(readers).toHaveLength(2);
  for (const reader of readers) {
    expect(reader.via.map((value) => value.name).sort()).toEqual([
      "GET /prefix/projects/{x}/enabled",
      "GET /prefix/projects/{x}/sources",
      "GET /prefix/settings",
    ]);
  }
});

test("pairs Dispatch settings writes with their per-setting methods and repo placeholders", () => {
  const writer = rows.find(
    (row) =>
      row.from[0].file.endsWith("dispatch-commands/config.ts") && row.call.includes(".sendRoute")
  );
  expect(writer?.via.map((value) => value.name).sort()).toEqual([
    "DELETE /prefix/projects/{x}/enabled",
    "DELETE /prefix/projects/{x}/sources/{x}/{x}",
    "PUT /prefix/projects/{x}/enabled",
    "PUT /prefix/projects/{x}/sources/{x}/{x}",
    "PUT /prefix/settings",
  ]);
});

test("follows a private HTTP wrapper to each call that fixes its path, keeps a runtime caller open, and leaves escaped wrappers open", () => {
  expect(
    at("forwardHttp").map((row) => [
      row.from[0].symbol,
      row.from[0].line,
      row.via.map((via) => [via.name, Boolean(via.open)]),
    ])
  ).toEqual([
    ["forward", 4, [["", true]]],
    ["run", 6, [["GET /metadata/exchange", false]]],
    ["run", 7, [["GET /metadata/exchange", false]]],
    ["escaped", 10, [["", true]]],
    ["submit", 19, [["POST /api/issues/{x}/artifacts", false]]],
  ]);
  const forward = at("forwardHttp").find((row) => row.from[0].symbol === "forward");
  expect(forward?.via[0].open).toBe(
    "request path is supplied at runtime by parameter nextUrl, from the call at packages/pi-envoy/src/forwardHttp.ts:8 (run)"
  );
  const viaRead = at("forwardHttp").find((row) => row.from[0].line === 6);
  expect(viaRead?.via[0].how).toContain(
    "route supplied by the call at packages/pi-envoy/src/forwardHttp.ts:6 (run)"
  );
  expect(viaRead?.via[0].how).toContain("sent at packages/pi-envoy/src/forwardHttp.ts:3");
});

test("marks unescaped string path substitutions per route without marking encoded segments, numeric IDs or query values", () => {
  const routes = at("escaping").flatMap((row) => row.via);
  expect(Object.fromEntries(routes.map((via) => [via.name, via.escaped ?? null]))).toEqual({
    "GET /interests/{x}": false,
    "GET /roles/{x}": null,
    "GET /files/{x}": null,
    "GET /direct/{x}": false,
    "GET /safe/{x}": null,
    "GET /same/{x}": false,
    "GET /custom/{x}": false,
  });
});

test("distinguishes raw path arrays from paths encoded by the Dispatch client", () => {
  const form = at("forwardHttp").find((row) => row.from[0].symbol === "submit");
  const dispatch = rows.find((row) => row.from[0].symbol === "DispatchClient.act");
  expect(form?.via[0]).toMatchObject({ name: "POST /api/issues/{x}/artifacts", escaped: false });
  expect(dispatch?.via.filter((via) => via.pattern)).toHaveLength(2);
  for (const via of dispatch?.via ?? []) expect(via.escaped).toBeUndefined();
});

test("a WebSocket constructor does not wait for the upgrade, and the row names the open event's handler", () => {
  const openLine =
    sources.relay.split("\n").findIndex((line) => line.includes('addEventListener("open"')) + 1;
  const relay = at("relay");
  expect(relay).toEqual([
    expect.objectContaining({
      from: [expect.objectContaining({ symbol: "Relay.#connect" })],
      via: [expect.objectContaining({ medium: "websocket", name: "GET /v1/sessions/{x}/relay" })],
    }),
  ]);
  expect(relay[0].via[0].waits).toBeUndefined();
  expect(relay[0].via[0].how).toContain(
    `the constructor returns before the upgrade is answered; the open event is handled at ${plugin}/relay.ts:${openLine}`
  );
  const alias = at("socket");
  expect(alias[0].via[0].waits).toBeUndefined();
  expect(alias[0].via[0].how).toContain(
    "the constructor returns before the upgrade is answered; no open event handler"
  );
});

test("the Dispatch web app's and the plugins' sources are rows' sources; the web app's scripts are not", () => {
  const ends = rows.filter((row) =>
    ["packages/dispatch/web/src/api/ping.ts", "packages/dispatch/web/scripts/", "plugins/"].some(
      (prefix) => row.from[0].file.startsWith(prefix)
    )
  );
  expect(ends.map((row) => [row.from[0].file, row.name])).toEqual([
    ["packages/dispatch/web/src/api/ping.ts", "GET /api/v1/ping"],
    ["plugins/pi-dispatch/src/plugin.ts", "GET /api/v1/plugin"],
  ]);
});

test("a shared fetch with a runtime method and path is one row per call that supplies a fixed route", () => {
  const lineOf = (text: string) =>
    sources.shared.split("\n").findIndex((line) => line.includes(text)) + 1;
  const shared = at("shared");
  expect(
    shared.map((row) => [row.from[0].symbol, row.from[0].line, row.via.map((via) => via.name)])
  ).toEqual([
    ["state", lineOf("state: ()"), ["GET /v1/state"]],
    ["record", lineOf("record: ("), ["GET /v1/records/{x}"]],
    ["health", lineOf("health: ()"), ["GET /healthz"]],
    ["pause", lineOf("pause: ()"), ["POST /v1/pause"]],
    ["resume", lineOf("resume: ()"), ["POST /v1/resume"]],
    ["both", lineOf("export function both"), ["PUT /v1/dial"]],
  ]);
  for (const row of shared) expect(row.via[0].open).toBeUndefined();
  const pause = shared.find((row) => row.from[0].symbol === "pause")?.via[0];
  expect(pause?.how).toContain(
    `route supplied by the call at ${plugin}/shared.ts:${lineOf("pause: ()")} (pause)`
  );
  expect(pause?.how).toContain(`passed on at ${plugin}/shared.ts:${lineOf("const post")} (post)`);
  expect(pause?.how).toContain(`${plugin}/shared.ts:${lineOf("const read")} (read)`);
  expect(pause?.how).toContain(`sent at ${plugin}/shared.ts:${lineOf("fetchFn(")}`);
});

test("a customFetch send is one row at each openid-client call given its Configuration, for that call's endpoint and branch", () => {
  const file = "packages/cipher-client/src/broker-login.ts";
  const text = readFileSync(join(root, file), "utf8").split("\n");
  const lineOf = (part: string) => text.findIndex((line) => line.includes(part)) + 1;
  const broker = rows.filter((row) => row.from[0].file === file);
  expect(
    broker.map((row) => [
      row.from[0].symbol,
      row.call,
      row.via.map((via) => [via.name, via.store ?? null, Boolean(via.open)]),
    ])
  ).toEqual([
    [
      "login",
      "openid-client.initiateDeviceAuthorization",
      [["POST /v1/oauth/device_authorization", "broker", false]],
    ],
    ["poll", "openid-client.genericGrantRequest", [["POST /v1/oauth/token", "broker", false]]],
    ["exchange", "openid-client.genericGrantRequest", [["POST /v1/oauth/token", "broker", false]]],
    [
      `discovered callback at ${lineOf("fetch(url, { method: options.method })")}`,
      "fetch",
      [["", null, true]],
    ],
    ["discovered", "openid-client.genericGrantRequest", [["", "broker", true]]],
  ]);
  const unproved = `also sent at ${file}:${lineOf("? fetchImpl(url, requestInit")}`;
  const proved = `also sent at ${file}:${lineOf("const send = async () => fetchImpl(")}`;
  expect(broker[0].via[0].how).toContain(unproved);
  expect(broker[0].via[0].how).not.toContain(proved);
  expect(broker[1].via[0].how).toContain(proved);
  expect(broker[1].via[0].how).not.toContain(unproved);
  expect(broker[2].via[0].how).toContain(proved);
});

test("a call path through a branch its values rule out supplies no route", () => {
  expect(at("branch").map((row) => [row.from[0].symbol, row.name])).toEqual([
    ["signedPost", "POST /v1/signed"],
    ["plainGet", "GET /v1/plain"],
  ]);
});

test("a shared fetch that no caller gives a fixed route keeps one open via", () => {
  const relay = at("runtimeOnly").find((row) => row.from[0].symbol === "relay");
  expect(relay?.via).toHaveLength(1);
  expect(relay?.via[0].open).toBe("request path is supplied at runtime by parameter url");
  expect(relay?.via[0].how).toContain("none of the 2 call paths followed supplies a fixed route");
});
