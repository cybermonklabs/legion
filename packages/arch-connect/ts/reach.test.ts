import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { analyze, type Row } from "./analyze";
import {
  type Entry,
  markedEnds,
  type Placement,
  placement,
  placementProgram,
  programId,
} from "./placement";
import { compilerSetup } from "./project";

const root = mkdtempSync(join(tmpdir(), "arch-connect-ts-reach."));
const files: Record<string, string> = {
  "package.json": JSON.stringify({ name: "fixture", private: true }) + "\n",
  "packages/r/src/shared.ts":
    "export function forA() { return 1; }\nexport function forB() { return 2; }\nexport function nobody() { return 3; }\n",
  "packages/r/bin/a.ts": `import { forA } from "../src/shared";\nimport { createClient } from "../src/client";\nimport { spare } from "../src/spare";\nforA();\ncreateClient().read();\nvoid spare;\n`,
  "packages/r/src/spare.ts": "export const spare = { read: () => 9 };\n",
  "packages/r/bin/b.ts": `import { forB } from "../src/shared";\nforB();\n`,
  "packages/r/src/client.ts": `
export interface Client { read(): number; write(): number }
export function createClient(): Client {
  return { read: () => 1, write: () => 2 };
}
`,
  "packages/r/src/host.ts": `
export interface Tool { name: string; execute(): Promise<unknown> }
export interface PiApi {
  on(event: string, handler: (event: unknown) => void): void;
  registerTool(tool: Tool): void;
}
`,
  "packages/r/src/handlers.ts":
    "export function onStart() {}\nexport function onTurn() {}\nexport function run() {}\nexport function notRegistered() {}\n",
  "packages/r/ext/x.ts": `
import type { PiApi } from "../src/host";
import { notRegistered, onStart, onTurn, run } from "../src/handlers";
export function setForTests() { notRegistered(); }
export default function extension(pi: PiApi) {
  pi.on("session_start", onStart);
  pi.on("turn", () => onTurn());
  pi.registerTool({ name: "t", execute: async () => run() });
}
`,
  "packages/r/src/host2.ts": `
export interface Context { notify: (text: string) => void }
export interface PiApi2 {
  readonly on: (event: string, handler: (event: unknown, context: Context) => void) => void;
  readonly registerTool: (tool: { name: string; execute: () => Promise<unknown> }) => void;
}
`,
  "packages/r/ext/y.ts": `
import type { PiApi2 } from "../src/host2";
export default function extension(pi: PiApi2) {
  pi.on("turn", (_event, context) => { context.notify("x"); hostHandlerHit(); });
  pi.registerTool({ name: "t", execute: async () => hostToolHit() });
  const later = () => hostMiss();
  return later;
}
function hostHandlerHit() {}
function hostToolHit() { return 1; }
function hostMiss() {}
`,
  "packages/r/bin/s.ts": `
const idle = () => constMiss();
function constMiss() {}
const used = () => constHit();
function constHit() {}
function runIt(task: () => void) { task(); }
runIt(used);
function neverCalls(spare: () => void = () => defaultMiss()) { return spare === undefined; }
neverCalls();
function callsIt(task: () => void = () => defaultHit()) { task(); }
callsIt();
function defaultMiss() {}
function defaultHit() {}
export { idle };
`,
  "packages/r/bin/t.ts": `
interface Dial { dial(): void }
interface Other { other: number }
function dialPart() { const dial = () => partHit(); return { dial }; }
function use(scope: Dial & Other) { const { dial } = scope; dial(); }
function useRead(scope: Dial & Other) { scope.dial(); }
const part = dialPart();
use({ ...part, other: 1 });
useRead({ ...part, other: 2 });
function partHit() {}
`,
  "packages/r/bin/u.ts": `
class Uploader {
  artifact() { testedHit(); }
  get ready() { getterHit(); return true; }
}
function testedHit() {}
function getterHit() {}
function checkInput(value: unknown) {
  const input = value as { readonly artifact?: unknown; readonly ready?: unknown };
  return typeof input.artifact === "string" && input.ready === undefined;
}
checkInput(new Uploader());
class Sender { deliver() { deliverHit(); } }
function deliverHit() {}
function sendInput(value: unknown) {
  const input = value as { readonly deliver?: unknown; readonly other?: unknown };
  if (input.deliver === undefined) return;
  (input.deliver as () => void)();
}
sendInput(new Sender());
class Stopper { stop() { stopTestedHit(); } }
function stopTestedHit() {}
function probe(value: { readonly stop?: () => void }) { return typeof value.stop === "function"; }
probe(new Stopper());
`,
  "packages/r/bin/v.ts": `
class Finder {
  search() { searchHit(); }
  message() { messageHit(); }
}
function searchHit() {}
function messageHit() {}
class Runner { run(label: { readonly tag: "run" }): string { runHit(); return label.tag; } }
function runHit() {}
function keeper() { return (value?: unknown) => { numberKeptHit(); return value === undefined ? 0 : 1; }; }
function numberKeptHit() {}
function rejecter() { return (reason?: unknown): number => { rejectKeptHit(); return reason === undefined ? 0 : 1; }; }
function rejectKeptHit() {}
function parse(value: any) { return Date.parse(value.as_of); }
function redact(value: any) { return "text".replaceAll(value.pattern, ""); }
function conversation(value: unknown) {
  const input = value as { readonly message?: unknown };
  const held = { other: input.message };
  return held.other === undefined;
}
function go(value: unknown) {
  const runner = value as { readonly run: (label: { readonly tag: "run" }) => string };
  const run = runner.run;
  run({ tag: "run" });
}
const kept = [keeper(), rejecter()];
const finder = new Finder();
parse(finder);
redact(finder);
conversation(finder);
go(new Runner());
const count = Number(String(kept.length));
const { promise, reject } = Promise.withResolvers<void>();
reject(count);
promise.catch(() => undefined);
`,
  "packages/r/bin/c.ts": `
import { used } from "../src/lazy-host";
used();
const lazy = await import("../src/lazy-now");
lazy.go();
function startWorker() { return new Worker(new URL("../src/w.ts", import.meta.url)); }
startWorker();
`,
  "packages/r/src/lazy-host.ts": `
export function used() {}
export async function never() {
  await import("./lazy-never");
  return new Worker(new URL("./w-never.ts", import.meta.url));
}
`,
  "packages/r/src/lazy-now.ts": "export function go() {}\nexport function stay() {}\n",
  "packages/r/src/lazy-never.ts": "export const loaded = 1;\n",
  "packages/r/src/w.ts": "export const worker = 1;\n",
  "packages/r/src/w-never.ts": "export const worker = 2;\n",
  "packages/r/bin/d.ts": `import { make } from "../src/svc";\nconst service = make();\n(service as any)\n  .stop();\n`,
  "packages/r/src/svc.ts": `
export class Service { start() { return 1; } stop() { return 2; } }
export class Never { stop() { return 3; } }
export function make() { return new Service(); }
`,
  "packages/r/src/table.ts": `
export interface Command { run(input: string): Promise<string> }
function wrap(run: (input: string) => Promise<string>): Command { return { run }; }
async function cmdA(input: string) { return "a" + input; }
async function cmdB(input: string) { return "b" + input; }
export const table: Record<"a" | "b", Command> = { a: wrap(cmdA), b: wrap(cmdB) };
export function execute(name: "a" | "b", input: string) { return table[name].run(input); }
`,
  "packages/r/bin/f.ts": `import { table } from "../src/table";\nexport const size = Object.keys(table).length;\n`,
  "packages/r/bin/g.ts": `import { execute } from "../src/table";\nawait execute("a", "x");\n`,
  "packages/r/src/hof.ts": `
export async function retry<T>(op: () => Promise<T>): Promise<T> { return await op(); }
let stash: ((text: string) => void) | undefined;
export function keep(fn: (text: string) => void) { stash = fn; }
export function memo<T>(make: () => T): () => T { let value: T | undefined; return () => (value ??= make()); }
export async function hofHit() { return 1; }
export function keptMiss(text: string) { void text; }
export function memoHit() { return 2; }
`,
  "packages/r/bin/h.ts": `
import { hofHit, keep, keptMiss, memo, memoHit, retry } from "../src/hof";
await retry(() => hofHit());
keep(keptMiss);
const get = memo(memoHit);
get();
function helper(fn: () => void) { fn(); }
helper(() => helper(() => lateHit()));
function lateHit() {}
`,
  "packages/r/src/extlib.d.ts": `
export interface Handlers { fetch(request: string): string; socket?: { message(text: string): void } }
export declare function serve(options: Handlers): void;
export declare class Stream { push(chunk: string): void; protected read(size: number): void }
export declare function log(value: unknown): void;
export interface Schema { _def: Record<string, any>; parse(value: unknown): unknown }
export declare function object<T extends Record<string, Schema>>(shape: T): Schema;
export declare function string(): Schema;
export declare function register(handlers: Record<string, (input: string) => void>): void;
export interface Plugin { setup(): void }
export declare function use<P extends Plugin>(plugin: P): void;
export declare function mount(options: { schema: Schema }): void;
export declare function keepIt<T extends unknown>(value: T): void;
export declare function start(job: { begin(): void }): void;
export declare function defer(fn: () => void): void;
export declare function looseObject<T extends Record<string, any>>(shape: T): Schema;
export declare function count(counters: Record<string, (input: string) => number>): void;
`,
  "packages/r/bin/q.ts": `
import { defer, keepIt, start, use } from "../src/extlib";
defer(() => deferredHit());
function deferredHit() {}
keepIt({ toJSON: () => keptJsonMiss() });
function keptJsonMiss() { return ""; }
start(JSON.parse("{}"));
export const beginner = { begin: () => beginMiss() };
function beginMiss() {}
const list: { step(): void; toString(): string }[] = [];
list.push({ step: () => pushedMiss(), toString: () => protocolMiss() });
use({ setup: () => setupHit(), extra: () => extraMiss() });
const live = { run: () => dataMiss() };
JSON.parse("{}").run();
function pushedMiss() {}
function protocolMiss() { return ""; }
function setupHit() {}
function extraMiss() {}
function dataMiss() {}
export { live };
`,
  "packages/r/bin/p.ts": `
import { pickKept } from "../src/untyped2";
export const kept = pickKept();
// @ts-ignore: a module without types
const [{ loadIt }] = await Promise.all([import("no-such-module-for-fixture-2")]);
loadIt(1);
// @ts-ignore: a module without types
const { loadOther } = await import("no-such-module-for-fixture-3");
loadOther(2);
`,
  "packages/r/bin/m.ts": `
import { count, looseObject, mount, object, string, type Schema } from "../src/extlib";
// A record of the library's own objects, handed to a parameter typed as a record of anything.
function withExtra<Shape extends Record<string, Schema>>(shape: Shape) { return looseObject({ ...shape, extra: string() }); }
export const loose = withExtra({ name: string() });
// An empty object literal, handed to the same parameter.
export const empty = looseObject({});
const unused = { leave: () => emptyMiss() };
function emptyMiss() {}
export { unused };
const spare = { walk: () => recordMiss() };
function recordMiss() {}
// A record of the repository's functions, handed to library code that calls them.
const counters: Record<string, (input: string) => number> = { a: () => recordHit() };
count(counters);
function recordHit() { return 1; }
export { spare };
const command = { run: () => commandMiss() };
function commandMiss() {}
export const shape = object({ name: string() });
mount({ schema: shape });
// An object of the repository's that fits the library's own type, never handed to it.
const lookalike = { _def: {}, parse: (value: unknown) => lookalikeMiss(value) };
function lookalikeMiss(value: unknown) { return value; }
export { command, lookalike };
`,
  "packages/r/bin/n.ts": `
import { register } from "../src/extlib";
const table: Record<string, any> = { go: () => openHit() };
function openHit() {}
register(table);
`,
  "packages/r/src/untyped2.ts":
    "export function pickKept() { return keptByLib; }\nfunction keptByLib() { return 1; }\n",
  "packages/r/bin/o.ts": `
// @ts-ignore: a module without types
import { libCall } from "no-such-module-for-fixture";
import { pickKept } from "../src/untyped2";
export const kept = pickKept();
libCall(1);
`,
  "packages/r/bin/i.ts": `
import { log, serve, Stream } from "../src/extlib";
function onFetch(request: string) { return request; }
function onMessage(text: string) { void text; }
serve({ fetch: onFetch, socket: { message: onMessage } });
export const other = { fetch: () => fetchMiss() };
function fetchMiss() {}
class Mine extends Stream { protected override read() { this.push(fromStream()); } spare() {} }
function fromStream() { return "x"; }
new Mine();
log({ toJSON: () => jsonHit(), other: () => jsonMiss() });
function jsonHit() { return 1; }
function jsonMiss() { return 2; }
`,
  "packages/r/src/verbs.ts": "export function verbOne() {}\nexport function verbTwo() {}\n",
  "packages/r/bin/j.ts": `import * as verbs from "../src/verbs";\nconst name = String(Date.now()) as "verbOne" | "verbTwo";\nverbs[name]();\n`,
  "packages/r/src/holder.ts": `
export class Holder { constructor(private readonly run: () => number) {} go() { return this.run(); } }
export function heldHit() { return 1; }
export function heldMiss(text: string) { return text; }
`,
  "packages/r/bin/k.ts": `import { Holder, heldHit, heldMiss } from "../src/holder";\nnew Holder(heldHit).go();\nexport const spare = heldMiss;\n`,
  "packages/r/src/untyped.ts":
    "export function pick() { return untypedHit; }\nfunction untypedHit() { return 1; }\n",
  "packages/r/bin/l.ts": `import { pick } from "../src/untyped";\nconst cb: any = pick();\ncb();\n`,
  "packages/envoy-client/src/fixture-http.ts": `
export function one() { return fetch("https://example.test/one"); }
export function two() { return fetch("https://example.test/two"); }
export function three() { return fetch("https://example.test/three"); }
`,
  "packages/envoy-client/bin/control.ts": `import { one } from "../src/fixture-http";\nawait one();\n`,
  "packages/r/bin/e.ts": `import { go } from "../src/runner";\ngo();\n`,
  "packages/r/src/runner.ts": `
interface Runner { run(): void }
function hit() {}
function miss() {}
class Impl implements Runner { run() { hit(); } }
class Unused implements Runner { run() { miss(); } }
function drive(runner: Runner) { runner.run(); }
export function go() { drive(new Impl()); }
export function idle(): Runner { return new Unused(); }
`,
  "packages/r/bin/w.ts": `
import { settleAll } from "../src/settle";
settleAll();
`,
  "packages/r/src/settle.ts": `
import { gateFetch, send, sendOther, twoCuts } from "../../envoy-client/src/fixture-settle";
export class Stream { constructor(readonly text: string) {} }
function report(request: { requestKey: string } | { receiptId: string }) {
  if ("requestKey" in request) return putHit();
  return inKept(request.receiptId);
}
function putHit() { return 1; }
function inKept(id: string) { return id.length; }
function check(value: Stream | string) { return value instanceof Stream ? streamHit() : textKept(); }
function streamHit() { return 1; }
function textKept() { return 2; }
function byKind(owner: { kind: "issue" } | { kind: "project" }) { return owner.kind === "project" ? projectKept() : issueHit(); }
function projectKept() { return 1; }
function issueHit() { return 2; }
function byType(owner: { kind: "issue" } | { kind: "project" }) { return owner.kind === "project" ? typedKept() : typedHit(); }
function typedKept() { return 1; }
function typedHit() { return 2; }
function byShort(owner: { kind: "issue" } | { kind: "project" }) { return owner.kind === "project" ? shortKept() : shortHit(); }
function shortKept() { return 1; }
function shortHit() { return 2; }
function resolveRef(ref: string) {
  if (!ref.includes("#")) { return ref; }
  return flowKept(ref);
}
function flowKept(ref: string) { return ref; }
function attempt(body: string | Stream) {
  const sent = typeof body === "string" ? new Stream(body) : body;
  if (sent.text === "") computedKept();
}
function computedKept() {}
function outer(flag: boolean) { return inner(flag); }
function inner(flag: boolean) { return flag ? innerHit() : passKept(); }
function innerHit() { return 1; }
function passKept() { return 2; }
function deep1(flag: boolean) { return deep2(flag); }
function deep2(flag: boolean) { return deep3(flag); }
function deep3(flag: boolean) { return deep4(flag); }
function deep4(flag: boolean) { return deep5(flag); }
function deep5(flag: boolean) { return flag ? deepHit() : deepKept(); }
function deepHit() { return 1; }
function deepKept() { return 2; }
function both(flag: boolean) { return flag ? unionHit() : otherHit(); }
function unionHit() { return 1; }
function otherHit() { return 2; }
function capped(flag: boolean) { return flag ? cappedHit() : cappedKept(); }
function cappedHit() { return 1; }
function cappedKept() { return 2; }
function cb(flag: boolean) { return flag ? cbHit() : cbKept(); }
function cbHit() { return 1; }
function cbKept() { return 2; }
let ready = Date.now() > 0;
function gate() { if (ready) stateHit(); }
function stateHit() { ready = false; }
function elseExit(flag: boolean) {
  if (flag) { flag = !flag; } else { throw new Error("no"); }
  return afterKept();
}
function afterKept() { return 1; }
function pick(kind: "a" | "b" | "c") {
  switch (kind) {
    case "a":
    case "b": return fallHit();
    case "c": return caseKept();
    default: return defaultKept();
  }
}
function fallHit() { return 1; }
function caseKept() { return 2; }
function defaultKept() { return 3; }
const LABEL = String(Date.now());
function pickLabel(kind: string) {
  switch (kind) {
    case LABEL: return labelKept();
    default: return labelDefaultKept();
  }
}
function labelKept() { return 1; }
function labelDefaultKept() { return 2; }
function maybe(flag: boolean) { return flag && andKept(); }
function andKept() { return true; }
function orElse(value: string) { return value || orKept(); }
function orKept() { return "b"; }
function fallback(value?: string) { return value ?? nullishKept(); }
function nullishKept() { return "c"; }
function optional(value?: string) { return value === undefined ? undefinedHit() : definedKept(); }
function undefinedHit() { return 1; }
function definedKept() { return 2; }
function withDefault(flag = true) { return flag ? defaultParamHit() : defaultParamKept(); }
function defaultParamHit() { return 1; }
function defaultParamKept() { return 2; }
function numbers(count: number, value: string | null) { return count === 1 && value === null ? numberHit() : numberKept(); }
function numberHit() { return 1; }
function numberKept() { return 2; }
function typeKind(value: string | number) { return typeof value === "string" ? typeofHit() : typeofKept(); }
function typeofHit() { return 1; }
function typeofKept() { return 2; }
function hasObject(value?: { a: number }) { return value === undefined ? noObjectKept() : objectHit(); }
function noObjectKept() { return 1; }
function objectHit() { return 2; }
function same(a: object, b: object) { return a === b ? sameKept() : differentKept(); }
function sameKept() { return 1; }
function differentKept() { return 2; }
function loose(value?: string) { return value == null ? looseHit() : looseKept(); }
function looseHit() { return 1; }
function looseKept() { return 2; }
function andTest(a: boolean, b: boolean) { if (a && b) andAndKept(); else andElseHit(); }
function andAndKept() {}
function andElseHit() {}
function orTest(a: boolean, b?: string) { if (a || b) orHit(); if (b ?? a) coalesceHit(); }
function orHit() {}
function coalesceHit() {}
class Plain { readonly plain = true; }
class Sub extends Stream {}
function checkText(value: Stream | string) { return value instanceof Stream ? primitiveKept() : primitiveHit(); }
function primitiveKept() { return 1; }
function primitiveHit() { return 2; }
function checkPlain(value: Stream | Plain) { return value instanceof Stream ? plainKept() : plainHit(); }
function plainKept() { return 1; }
function plainHit() { return 2; }
function checkSub(value: Stream) { return value instanceof Stream ? subThen() : subElse(); }
function subThen() { return 1; }
function subElse() { return 2; }
function spreadKind(owner: { kind: string }) { return owner.kind === "x" ? spreadThen() : spreadElse(); }
function spreadThen() { return 1; }
function spreadElse() { return 2; }
function spreadIn(request: object) { return "k" in request ? spreadInThen() : spreadInElse(); }
function spreadInThen() { return 1; }
function spreadInElse() { return 2; }
function spreadArgs(a: boolean, b: boolean) { return b ? spreadArgThen() : spreadArgElse(a); }
function spreadArgThen() { return 1; }
function spreadArgElse(a: boolean) { return a; }
function rest(...flags: boolean[]) { return flags ? restHit() : restKept(); }
function restHit() { return 1; }
function restKept() { return 2; }
function makeIn(flag: boolean) { return flag ? { runCreated: () => createdKept() } : undefined; }
function createdKept() { return 1; }
function useMade(made: { runCreated(): number } | undefined) { return made?.runCreated(); }
const kept = new WeakMap<object, () => number>();
function keep(key: object) { kept.set(key, () => storedKept()); }
function storedKept() { return 1; }
export function takeBack(key: object) { return kept.get(key)?.(); }
const taken = new Map<string, () => number>();
taken.set("a", () => takenHit());
function takenHit() { return 1; }
function keepIn(map: Map<string, () => number>) { map.set("x", () => paramStoredHit()); }
function paramStoredHit() { return 1; }
function destructuredParam({ flag }: { flag: boolean }) { return flag ? destructuredKept() : destructuredHit(); }
function destructuredKept() { return 1; }
function destructuredHit() { return 2; }
class Holder { constructor(readonly on: boolean) {} go() { return this.on ? holderThen() : holderElse(); } }
function holderThen() { return 1; }
function holderElse() { return 2; }
function selfTake() {
  const local = new Map<string, () => number>();
  const value = local.get("a");
  local.set("a", () => selfHit());
  return value;
}
function selfHit() { return 1; }
const registry = { set(fn: () => number) { return fn(); } };
function registryHit() { return 1; }
const typedFn: (flag: boolean) => number = (flag) => flag ? typedFnThen() : typedFnElse();
function typedFnThen() { return 1; }
function typedFnElse() { return 2; }
export function settleAll() {
  destructuredParam({ flag: false });
  new Holder(true).go();
  selfTake();
  registry.set(() => registryHit());
  typedFn(true);
  report({ requestKey: "k" });
  check(new Stream("x"));
  byKind({ kind: "issue" });
  const issueOwner = ownerOfIssue();
  byType(issueOwner);
  const kind = "issue" as const;
  byShort({ kind });
  resolveRef(String(Date.now()));
  attempt(String(Date.now()));
  outer(true);
  deep1(true);
  both(true);
  both(false);
  ${"capped(true);\n  ".repeat(33)}cb(true);
  [true].map(cb);
  gate();
  elseExit(false);
  pick("a");
  pickLabel("x");
  maybe(false);
  orElse("a");
  fallback("a");
  optional();
  withDefault();
  numbers(1, null);
  typeKind("s");
  hasObject({ a: 1 });
  same({}, {});
  loose();
  andTest(true, false);
  orTest(false, "x");
  checkText("x");
  checkPlain(new Plain());
  checkSub(new Sub("x"));
  spreadKind({ ...{ kind: "x" } });
  spreadIn({ ...{ k: 1 } });
  spreadArgs(...([true, true] as const), false);
  rest(false);
  send({ requestKey: "k" });
  gateFetch(false);
  sendOther(true); twoCuts(false, false);
  useMade(makeIn(false));
  keep({});
  keepIn(new Map());
  mapIn(false);
  fixedMode();
  new Reporter().send("k");
  const lax = new Lax();
  lax.go(true);
  holdGo(true, lax.go);
  const owned = { kind: "issue" };
  constOwner(owned);
  let copied = "";
  copied = owned.kind;
  void copied;
  const bent = { kind: "issue" };
  bent.kind = "project";
  bentOwner(bent);
  let counted = 0;
  counted++;
  letCount(counted);
  const bracket = { kind: "issue" };
  bracket["kind"] = "project";
  bracketOwner(bracket);
  const { kind: pulled = "issue" } = { kind: "project" };
  pulledKind(pulled);
  const twice = new Twice();
  twice.go(true);
  twice.go(false);
  turnBoth(new TurnImpl());
  const spin = makeSpin();
  spinBoth(spin);
  stepRead(new StepImpl());
  const fetched = issueKind();
  typedConst(fetched);
  options("k");
  options("k", { mode: "y" });
  restOptions({});
  armGate("a");
  twoArms("a");
  linkGate("a");
  valueGate("a"); outerGate("a"); hoistGate(true, "a"); keepRef(); keepNamed(); keepNever(); dupGate("a"); runMade(madeGate("a")); longGate({});
  return taken.get("a")?.();
}
function mapIn(flag: boolean) { return flag ? [1].map((value) => mappedKept(value)) : []; }
function mappedKept(value: number) { return value; }
class Reporter {
  send(key: string) { return this.#report({ requestKey: key }); }
  #report(request: { requestKey: string } | { receiptId: string }) { return "requestKey" in request ? methodPutHit() : methodGetKept(); }
}
function methodPutHit() { return 1; }
function methodGetKept() { return 2; }
class Lax { go(flag: boolean) { return flag ? laxThenHit() : laxElseHit(); } }
function laxThenHit() { return 1; }
function laxElseHit() { return 2; }
function holdGo(_flag: boolean, go: unknown) { return go; }
const MODE = "a" as const;
function fixedMode() { return MODE === "b" ? fixedHit() : 0; }
function fixedHit() { return 1; }
function constOwner(owner: { kind: string }) { return owner.kind === "project" ? constProjectKept() : constIssueHit(); }
function constProjectKept() { return 1; }
function constIssueHit() { return 2; }
function bentOwner(owner: { kind: string }) { return owner.kind === "project" ? bentProjectHit() : bentIssueHit(); }
function bentProjectHit() { return 1; }
function bentIssueHit() { return 2; }
function letCount(count: number) { return count === 0 ? letZeroHit() : letMoreHit(); }
function letZeroHit() { return 1; }
function letMoreHit() { return 2; }
function bracketOwner(owner: { kind: string }) { return owner.kind === "project" ? bracketProjectHit() : bracketIssueHit(); }
function bracketProjectHit() { return 1; }
function bracketIssueHit() { return 2; }
function pulledKind(kind: string) { return kind === "project" ? pulledProjectHit() : pulledIssueHit(); }
function pulledProjectHit() { return 1; }
function pulledIssueHit() { return 2; }
class Twice { go(flag: boolean) { return flag ? twiceThenHit() : twiceElseHit(); } }
function twiceThenHit() { return 1; }
function twiceElseHit() { return 2; }
declare function ownerOfIssue(): { kind: "issue" };
interface Turner { turn(flag: boolean): number }
class TurnImpl implements Turner { turn(flag: boolean) { return flag ? turnThenHit() : turnElseHit(); } }
function turnThenHit() { return 1; }
function turnElseHit() { return 2; }
function turnBoth(turner: Turner) { turner.turn(true); turner.turn(false); }
interface Spinner { spin(flag: boolean): number }
class SpinImpl implements Spinner { spin(flag: boolean) { return flag ? spinThenHit() : spinElseHit(); } }
function spinThenHit() { return 1; }
function spinElseHit() { return 2; }
function spinBoth(spinner: Spinner) { spinner.spin(true); spinner.spin(false); }
function makeSpin() { return new SpinImpl(); }
interface Stepper { step(flag: boolean): number }
class StepImpl implements Stepper { step(flag: boolean) { return flag ? stepThenHit() : stepElseHit(); } }
function stepThenHit() { return 1; }
function stepElseHit() { return 2; }
function stepRead(stepper: Stepper) { stepper.step(true); holdGo(true, stepper.step); }
declare function issueKind(): "issue";
function typedConst(kind: string) { return kind === "project" ? typedConstKept() : typedConstHit(); }
function typedConstKept() { return 1; }
function typedConstHit() { return 2; }
function options(key: string, { live = true, mode }: { live?: boolean; mode?: string } = {}) {
  if (!live) optionDeadKept();
  return mode === "x" ? optionModeKept() : optionModeHit(key);
}
function optionDeadKept() { return 1; }
function optionModeKept() { return 2; }
function optionModeHit(key: string) { return key; }
function restOptions({ ...others }: { others?: boolean }) { return others ? restOptionsHit() : restOptionsElse(); }
function restOptionsHit() { return 1; }
function restOptionsElse() { return 2; }
function armGate(kind: "a" | "b") { if (kind === "b") armTarget("x"); return armTarget("y"); }
function armTarget(value: string) { return value === "x" ? armXKept() : armYHit(); }
function armXKept() { return 1; }
function armYHit() { return 2; }
function twoArms(kind: "a" | "b" | "c") { if (kind === "b") sharedHelper(); if (kind === "c") sharedHelper(); }
function sharedHelper() { return 1; }
function linkGate(kind: "a" | "b" | "c") { if (kind === "b") linkFirst(); if (kind === "c") linkSecond(); }
function linkFirst() { return linkLeaf(); }
function linkSecond() { return linkLeaf(); }
function linkLeaf() { return 1; }
function valueGate(kind: "a" | "b" | "c") { if (kind === "b") valueHelper(); if (kind === "c") callValue(valueHelper); }
function callValue(fn: () => number) { return fn(); }
function valueHelper() { return 1; }
function outerGate(kind: "a" | "b") { if (kind === "b") return lostOuter(); return 0; }
function lostOuter() { return [1].map((value) => nestedLeaf(value)); }
function nestedLeaf(value: number) { return value; }
function hoistGate(stop: boolean, kind: "a" | "b") {
  if (kind === "b") hoistLater();
  if (stop) return 0;
  function hoistLater() { return 1; }
  return 1;
}
const refs = new Set<() => number>();
function keepRef() { refs.add(refStored); }
function refStored() { return 1; }
const held = new Set<() => number>();
function keepNamed() { const later = () => namedLeaf(); held.add(later); }
function namedLeaf() { return 1; }
const never = new Set<() => number>();
function keepNever() { never.add(() => neverLeaf()); }
function neverLeaf() { return 1; }
function dupGate(kind: "a" | "b") { if (kind === "b") { dupLeaf(); dupLeaf(); } }
function dupLeaf() { return 1; }
class Made { run() { return madeLeaf(); } }
function madeLeaf() { return 1; }
function madeGate(kind: "a" | "b") { return kind === "b" ? new Made() : undefined; }
function runMade(made: { run(): number } | undefined) { return made?.run(); }
function longGate(options: { retryUnansweredConditionally?: boolean }) {
  if (options.retryUnansweredConditionally !== true || options.retryUnansweredConditionally === undefined) return 1;
  return longKept();
}
function longKept() { return 1; }
`,
  "packages/envoy-client/src/fixture-settle.ts": `
export function send(request: { requestKey: string } | { receiptId: string }) {
  if ("requestKey" in request) return fetch("https://example.test/put", { method: "PUT" });
  return fetch("https://example.test/get/" + request.receiptId);
}
function getOnly() { return fetch("https://example.test/only"); }
export function gateFetch(flag: boolean) { return flag ? getOnly() : undefined; }
function otherKept() {}
export function sendOther(flag: boolean) {
  if (!flag) otherKept();
  return fetch("https://example.test/other");
}
export function twoCuts(a: boolean, b: boolean) {
  if (a) fetch("https://example.test/a");
  if (b) fetch("https://example.test/b");
}
`,
  "packages/r/bin/y.ts": `
function promiseMiss() { return 1; }
function elementHit() { return 2; }
function keepForPromise() { return (reason: Error) => { promiseMiss(); void reason; }; }
function keepForArray() { return (value: number) => { elementHit(); return value; }; }
const kept = [keepForPromise()];
const handlers: ((value: number) => number)[] = [keepForArray()];
handlers.forEach((handler) => handler(1));
export const settled = new Promise<void>((resolve, reject) => {
  const stop = () => reject(new Error(String(kept.length)));
  stop();
  resolve();
});
function runnerHit() { return 3; }
function makeRunner() { return (name: string) => { runnerHit(); return name; }; }
const runners = [makeRunner()];
function withRunner(use: (run: (name: string) => string) => string) { return use(runners[0]); }
withRunner((run) => run("a"));
`,
  "packages/r/bin/z.ts": `
interface Picked { take(): number; give(): number }
function pickedHit() { return 1; }
function pickedMiss() { return 2; }
function makePicked(): Picked {
  const made: Picked = { take: () => pickedHit(), give: () => pickedMiss() };
  return made;
}
function usePicked(options: { readonly picked: Pick<Picked, "take"> }) { return options.picked.take(); }
usePicked({ picked: makePicked() });
function entryMessage(entry: unknown) {
  if (typeof entry !== "object" || entry === null || !("message" in entry)) return undefined;
  const { message } = entry;
  return message;
}
class Poster { message() { return destructuredMiss(); } }
function destructuredMiss() { return 1; }
interface Context { name: string }
function maker() { return (context: Context) => { objectParamMiss(); return context.name; }; }
function objectParamMiss() {}
function teller() { return (context: Context): void => { unknownParamMiss(); void context; }; }
function unknownParamMiss() {}
function readOnce<T>(read: (value: object) => T) { return (value: object) => read(value); }
const waiters: { reject: (error: unknown) => void }[] = [];
const made = [maker(), teller()];
new Poster();
entryMessage(JSON.parse("{}"));
readOnce((value) => value)({});
for (const waiter of waiters) waiter.reject(new Error(String(made.length)));
`,
};

const entryFiles = [
  ...[
    "a",
    "b",
    "c",
    "d",
    "e",
    "f",
    "g",
    "h",
    "i",
    "j",
    "k",
    "l",
    "m",
    "n",
    "o",
    "p",
    "q",
    "s",
    "t",
    "u",
    "v",
    "w",
    "y",
    "z",
  ].map((name) => `packages/r/bin/${name}.ts`),
  "packages/r/ext/x.ts",
  "packages/r/ext/y.ts",
  "packages/envoy-client/bin/control.ts",
];
const id = (file: string) => programId(`packages/r/${file}`);
const at = (file: string, fn: string) => placed.by_function[`packages/r/${file}#${fn}`];
const overFor = (file: string) =>
  placed.over_reach.filter((entry) => entry.file === `packages/r/${file}`);
let placed: Placement;
let rows: Row[];
let strict: boolean | undefined;

beforeAll(() => {
  for (const [file, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, file)), { recursive: true });
    writeFileSync(join(root, file), text);
  }
  const setup = compilerSetup(
    root,
    dirname(readlinkSync(join(import.meta.dir, "node_modules", "typescript")))
  );
  strict = setup.options.strict;
  const entries: Entry[] = entryFiles.map((file) => ({
    file,
    name: file,
    outputs: [],
    built: [],
    starts: [{ started_by: "person", file, line: 1, why: "fixture" }],
    calls: file.includes("/ext/") ? "default" : undefined,
  }));
  const built = placementProgram(
    entries.map((entry) => join(root, entry.file)),
    setup.options,
    setup.host,
    root
  );
  placed = placement(built, root, setup.resolved, entries);
  rows = analyze(built, root);
});

test("the generator's program has the repository's strict checks", () => {
  expect(strict).toBe(true);
});

test("two entries sharing a file each place only the functions they reach", () => {
  expect(placed.by_file["packages/r/src/shared.ts"]).toEqual([id("bin/a.ts"), id("bin/b.ts")]);
  expect(at("src/shared.ts", "forA")).toEqual([id("bin/a.ts")]);
  expect(at("src/shared.ts", "forB")).toEqual([id("bin/b.ts")]);
  expect(at("src/shared.ts", "<module>")).toEqual([id("bin/a.ts"), id("bin/b.ts")]);
});

test("an exported function nothing reaches is placed nowhere", () => {
  expect(at("src/shared.ts", "nobody")).toEqual([]);
  expect(at("src/runner.ts", "idle")).toEqual([]);
});

test("the host calls an extension's default export; the handlers and tools it registers are reached", () => {
  expect(at("ext/x.ts", "extension")).toEqual([id("ext/x.ts")]);
  expect(at("src/handlers.ts", "onStart")).toEqual([id("ext/x.ts")]);
  expect(at("src/handlers.ts", "onTurn")).toEqual([id("ext/x.ts")]);
  expect(at("src/handlers.ts", "run")).toEqual([id("ext/x.ts")]);
  expect(at("ext/x.ts", "setForTests")).toEqual([]);
  expect(at("src/handlers.ts", "notRegistered")).toEqual([]);
});

test("a call through an interface reaches that member only, of the objects reached code creates", () => {
  expect(at("src/client.ts", "read")).toEqual([id("bin/a.ts")]);
  expect(at("src/client.ts", "write")).toEqual([]);
  expect(at("src/spare.ts", "read")).toEqual([]);
});

test("methods of classes reached code creates run when called through their interface", () => {
  expect(at("src/runner.ts", "Impl.run")).toEqual([id("bin/e.ts")]);
  expect(at("src/runner.ts", "hit")).toEqual([id("bin/e.ts")]);
  expect(at("src/runner.ts", "Unused.run")).toEqual([]);
  expect(at("src/runner.ts", "miss")).toEqual([]);
});

test("import() and Worker URLs load modules only from reached code", () => {
  expect(placed.by_file["packages/r/src/lazy-never.ts"]).toEqual([id("bin/c.ts")]);
  expect(at("src/lazy-never.ts", "<module>")).toEqual([]);
  expect(at("src/w-never.ts", "<module>")).toEqual([]);
  expect(at("src/lazy-now.ts", "<module>")).toEqual([id("bin/c.ts")]);
  expect(at("src/lazy-now.ts", "go")).toEqual([id("bin/c.ts")]);
  expect(at("src/lazy-now.ts", "stay")).toEqual([]);
  expect(at("src/w.ts", "<module>")).toEqual([id("bin/c.ts")]);
});

test("a call through an untyped value reaches the live members of that name and is listed as over-reach", () => {
  expect(at("src/svc.ts", "Service.stop")).toEqual([id("bin/d.ts")]);
  expect(at("src/svc.ts", "Service.start")).toEqual([]);
  expect(at("src/svc.ts", "Never.stop")).toEqual([]);
  expect(overFor("src/svc.ts")).toEqual([
    {
      file: "packages/r/src/svc.ts",
      function: "Service.stop",
      programs: [id("bin/d.ts")],
      reason: "called as (service as any) .stop() on an untyped value at packages/r/bin/d.ts:3",
    },
  ]);
});

test("functions a helper keeps as object members run only in a program that uses the member", () => {
  expect(at("src/table.ts", "wrap")).toEqual([id("bin/f.ts"), id("bin/g.ts")]);
  expect(at("src/table.ts", "cmdA")).toEqual([id("bin/g.ts")]);
  expect(at("src/table.ts", "cmdB")).toEqual([id("bin/g.ts")]);
});

test("functions passed to helpers run when the helper calls the parameter or a returned function is called", () => {
  expect(at("src/hof.ts", "hofHit")).toEqual([id("bin/h.ts")]);
  expect(at("src/hof.ts", "memoHit")).toEqual([id("bin/h.ts")]);
  expect(at("src/hof.ts", "keep")).toEqual([id("bin/h.ts")]);
  expect(at("src/hof.ts", "keptMiss")).toEqual([]);
  expect(at("bin/h.ts", "lateHit")).toEqual([id("bin/h.ts")]);
});

test("library code runs the handlers it is given, nested objects' too, and the runtime's own members", () => {
  expect(at("bin/i.ts", "onFetch")).toEqual([id("bin/i.ts")]);
  expect(at("bin/i.ts", "onMessage")).toEqual([id("bin/i.ts")]);
  expect(at("bin/i.ts", "jsonHit")).toEqual([id("bin/i.ts")]);
  expect(at("bin/i.ts", "jsonMiss")).toEqual([]);
  expect(at("bin/i.ts", "fetchMiss")).toEqual([]);
});

test("a library base class may call every method of its subclass: reached and listed as over-reach", () => {
  expect(at("bin/i.ts", "fromStream")).toEqual([id("bin/i.ts")]);
  expect(
    overFor("bin/i.ts")
      .map((entry) => entry.function)
      .sort()
  ).toEqual(["Mine.read", "Mine.spare"]);
  expect(overFor("bin/i.ts")[0].reason).toContain("whose base class is library code");
});

test("a module namespace read by a computed name reaches every function it exports, listed as over-reach", () => {
  expect(at("src/verbs.ts", "verbOne")).toEqual([id("bin/j.ts")]);
  expect(at("src/verbs.ts", "verbTwo")).toEqual([id("bin/j.ts")]);
  expect(overFor("src/verbs.ts").map((entry) => `${entry.function}: ${entry.reason}`)).toEqual([
    "verbOne: read as the computed member verbs[name] at packages/r/bin/j.ts:3",
    "verbTwo: read as the computed member verbs[name] at packages/r/bin/j.ts:3",
  ]);
});

test("a function a parameter property keeps runs through the field's function type; one only kept does not", () => {
  expect(at("src/holder.ts", "heldHit")).toEqual([id("bin/k.ts")]);
  expect(at("src/holder.ts", "heldMiss")).toEqual([]);
});

test("a call through an untyped value runs any function value the program keeps, listed as over-reach", () => {
  expect(at("src/untyped.ts", "untypedHit")).toEqual([id("bin/l.ts")]);
  expect(overFor("src/untyped.ts")).toEqual([
    {
      file: "packages/r/src/untyped.ts",
      function: "untypedHit",
      programs: [id("bin/l.ts")],
      reason: "called as cb() on an untyped value at packages/r/bin/l.ts:3",
    },
  ]);
});

test("library objects' own types are not followed into the repository's objects", () => {
  expect(at("bin/m.ts", "commandMiss")).toEqual([]);
});

test("an object every type fits, handed to library code, has every member reached and listed as over-reach", () => {
  expect(at("bin/n.ts", "openHit")).toEqual([id("bin/n.ts")]);
  expect(overFor("bin/n.ts").map((entry) => `${entry.function}: ${entry.reason}`)).toEqual([
    "go: a value of type Record<string, any> handed to library code at packages/r/bin/n.ts:5",
  ]);
});

test("an untyped function imported from a module without types runs only the function values it is handed", () => {
  expect(at("src/untyped2.ts", "pickKept")).toEqual([id("bin/o.ts"), id("bin/p.ts")]);
  expect(at("src/untyped2.ts", "keptByLib")).toEqual([]);
});

test("a library calls the members its own declaration names: none of a type argument's, a constraint's", () => {
  expect(at("bin/q.ts", "pushedMiss")).toEqual([]);
  expect(at("bin/q.ts", "protocolMiss")).toEqual([]);
  expect(at("bin/q.ts", "setupHit")).toEqual([id("bin/q.ts")]);
  expect(at("bin/q.ts", "extraMiss")).toEqual([]);
  expect(at("bin/q.ts", "keptJsonMiss")).toEqual([]);
});

test("a record handed to library code passes its values: functions run, library objects run nothing of ours", () => {
  expect(at("bin/m.ts", "recordMiss")).toEqual([]);
  expect(at("bin/m.ts", "recordHit")).toEqual([id("bin/m.ts")]);
  expect(overFor("bin/m.ts")).toEqual([]);
});

test("a host API's function-typed members run the host's code, which runs the handlers and tools it is handed", () => {
  expect(at("ext/y.ts", "hostHandlerHit")).toEqual([id("ext/y.ts")]);
  expect(at("ext/y.ts", "hostToolHit")).toEqual([id("ext/y.ts")]);
  expect(at("ext/y.ts", "hostMiss")).toEqual([]);
});

test("a function a const holds runs where the const is read; a parameter's default where the parameter is called", () => {
  expect(at("bin/s.ts", "constHit")).toEqual([id("bin/s.ts")]);
  expect(at("bin/s.ts", "constMiss")).toEqual([]);
  expect(at("bin/s.ts", "defaultHit")).toEqual([id("bin/s.ts")]);
  expect(at("bin/s.ts", "defaultMiss")).toEqual([]);
});

test("a member read whose value is only tested runs an accessor of that name, not a method", () => {
  expect(at("bin/u.ts", "testedHit")).toEqual([]);
  expect(at("bin/u.ts", "Uploader.artifact")).toEqual([]);
  expect(at("bin/u.ts", "getterHit")).toEqual([id("bin/u.ts")]);
  expect(at("bin/u.ts", "stopTestedHit")).toEqual([]);
  expect(at("bin/u.ts", "deliverHit")).toEqual([id("bin/u.ts")]);
});

test("an untyped value handed to a library's string parameter runs only the runtime's conversions, in a union too", () => {
  expect(at("bin/v.ts", "searchHit")).toEqual([]);
  expect(at("bin/v.ts", "Finder.search")).toEqual([]);
});

test("a member read through a type that says it is not a function, and not called there, runs only an accessor", () => {
  expect(at("bin/v.ts", "messageHit")).toEqual([]);
  expect(at("bin/v.ts", "runHit")).toEqual([id("bin/v.ts")]);
});

test("a function library code made (Number, a promise's reject) runs none of the functions the program keeps", () => {
  expect(at("bin/v.ts", "numberKeptHit")).toEqual([]);
  expect(at("bin/v.ts", "rejectKeptHit")).toEqual([]);
});

test("a member read through an intersection of parts comes from the part that declares it", () => {
  expect(at("bin/t.ts", "partHit")).toEqual([id("bin/t.ts")]);
  expect(at("bin/t.ts", "dial")).toEqual([id("bin/t.ts")]);
});

test("an empty object literal handed to library code runs nothing", () => {
  expect(at("bin/m.ts", "emptyMiss")).toEqual([]);
});

test("library code is not followed into its own types, which the repository's objects may fit", () => {
  expect(at("bin/m.ts", "lookalikeMiss")).toEqual([]);
});

test("a function handed to library code runs", () => {
  expect(at("bin/q.ts", "deferredHit")).toEqual([id("bin/q.ts")]);
});

test("a value library code made, handed back to library code, runs none of the repository's objects", () => {
  expect(at("bin/q.ts", "beginMiss")).toEqual([]);
});

test("a member call on a value library code made (parsed JSON) runs none of the repository's objects", () => {
  expect(at("bin/q.ts", "dataMiss")).toEqual([]);
});

test("control: a program that calls one of three HTTP functions in a module gets one line, not three", () => {
  const ends = rows
    .filter((row) => row.from[0].file === "packages/envoy-client/src/fixture-http.ts")
    .map((row) => row.from[0]);
  expect(ends.map((end) => end.symbol).sort()).toEqual(["one", "three", "two"]);
  const control = programId("packages/envoy-client/bin/control.ts");
  expect(ends.filter((end) => placed.by_file[end.file].includes(control))).toHaveLength(3);
  expect(
    ends
      .filter((end) => placed.by_function[`${end.file}#${end.symbol}`].includes(control))
      .map((end) => end.symbol)
  ).toEqual(["one"]);
});

const settle = (fn: string) => placed.pruned[`packages/r/src/settle.ts#${fn}`]?.[id("bin/w.ts")];
const decided = "which the arguments of every call here of the function holding it leave out";
const unreached = "this program does not reach it once the arms of branches";

test("a branch every reaching call's constant arguments decide: the program does not run the arm they do not take", () => {
  for (const fn of [
    "inKept",
    "textKept",
    "projectKept",
    "typedKept",
    "shortKept",
    "passKept",
    "afterKept",
    "caseKept",
    "defaultKept",
    "andKept",
    "orKept",
    "nullishKept",
    "definedKept",
    "defaultParamKept",
    "numberKept",
    "typeofKept",
    "noObjectKept",
    "looseKept",
    "andAndKept",
    "primitiveKept",
    "plainKept",
    "createdKept",
    "runCreated",
    "destructuredKept",
    "constProjectKept",
    "typedConstKept",
    "optionDeadKept",
    "optionModeKept",
    "armXKept",
  ]) {
    expect([fn, settle(fn)?.settled_why]).toEqual([fn, expect.stringContaining(decided)]);
  }
  expect(settle("inKept")).toMatchObject({
    program_settled: true,
    branch: { file: "packages/r/src/settle.ts", line: 5 },
    set_at: { line: 172 },
  });
  expect(settle("inKept")?.settled_why).toMatch(
    /^runs in this program only through the arm of the branch on "requestKey" in request at packages\/r\/src\/settle.ts:5, which/
  );
  expect(settle("dupLeaf")?.settled_why).toMatch(
    /^runs in this program only through the arm of the branch on kind === "b" at /
  );
  expect(settle("createdKept")).toMatchObject({ branch: { line: 136 } });
  expect(settle("runCreated")).toMatchObject({ branch: { line: 136 } });
  expect(settle("Reporter.#report")?.ranges).toHaveLength(1);
  expect(settle("methodGetKept")?.settled_why).toContain(decided);
  const written = Object.keys(placed.pruned).filter((key) =>
    key.startsWith("packages/r/src/settle.ts#mapIn callback at ")
  );
  expect(written.map((key) => placed.pruned[key][id("bin/w.ts")]?.settled_why)).toEqual([
    expect.stringContaining(decided),
  ]);
  for (const fn of ["sharedHelper", "linkLeaf"]) {
    const why = settle(fn)?.settled_why;
    expect([fn, why]).toEqual([
      fn,
      expect.stringContaining("runs in this program only through code it does not run: "),
    ]);
    expect([fn, why?.includes('kind === "b"'), why?.includes('kind === "c"')]).toEqual([
      fn,
      true,
      true,
    ]);
  }
  expect(settle("linkFirst")?.settled_why).toContain(decided);
  expect(settle("valueHelper")).toMatchObject({
    program_settled: true,
    settled_why: expect.stringContaining(unreached),
  });
  expect(settle("Made.run")?.settled_why).toContain(unreached);
  expect(settle("madeLeaf")?.settled_why).toContain(unreached);
  const nested = Object.keys(placed.pruned).filter((key) =>
    key.startsWith("packages/r/src/settle.ts#lostOuter callback at ")
  );
  expect(nested.map((key) => placed.pruned[key][id("bin/w.ts")]?.settled_why)).toEqual([
    expect.stringContaining('kind === "b"'),
  ]);
  expect(settle("nestedLeaf")?.settled_why).toContain('kind === "b"');
  expect(settle("hoistLater")?.settled_why).toContain('kind === "b"');
  expect(settle("hoistLater")?.settled_why).not.toContain("stop");
  expect(settle("longKept")?.settled_why).toContain(
    "on options.retryUnansweredConditionally !== true || options.re… at "
  );
  expect(
    placed.pruned["packages/envoy-client/src/fixture-settle.ts#otherKept"]?.[id("bin/w.ts")]
      ?.settled_why
  ).toContain(decided);
  expect(at("src/settle.ts", "inKept")).toEqual([id("bin/w.ts")]);
});

test("an arm some reaching call takes, and a branch that reads no parameter, are settled", () => {
  for (const fn of [
    "putHit",
    "streamHit",
    "issueHit",
    "typedHit",
    "shortHit",
    "innerHit",
    "unionHit",
    "otherHit",
    "cappedHit",
    "cbHit",
    "stateHit",
    "fallHit",
    "undefinedHit",
    "defaultParamHit",
    "numberHit",
    "typeofHit",
    "objectHit",
    "looseHit",
    "andElseHit",
    "orHit",
    "coalesceHit",
    "primitiveHit",
    "plainHit",
    "holderThen",
    "holderElse",
    "selfHit",
    "registryHit",
    "fixedHit",
    "methodPutHit",
    "laxThenHit",
    "laxElseHit",
    "destructuredHit",
    "constIssueHit",
    "bentProjectHit",
    "bentIssueHit",
    "letZeroHit",
    "letMoreHit",
    "typedConstHit",
    "bracketProjectHit",
    "bracketIssueHit",
    "pulledProjectHit",
    "pulledIssueHit",
    "twiceThenHit",
    "twiceElseHit",
    "turnThenHit",
    "turnElseHit",
    "spinThenHit",
    "spinElseHit",
    "stepThenHit",
    "stepElseHit",
    "optionModeHit",
    "restOptionsHit",
    "restOptionsElse",
    "armYHit",
  ]) {
    expect({ fn, marked: settle(fn) !== undefined }).toEqual({ fn, marked: false });
  }
});

test("a branch on a value some reaching call does not give cuts no arm", () => {
  for (const fn of [
    "flowKept",
    "computedKept",
    "labelKept",
    "labelDefaultKept",
    "sameKept",
    "differentKept",
    "subThen",
    "subElse",
    "spreadThen",
    "spreadElse",
    "spreadInThen",
    "spreadInElse",
    "spreadArgThen",
    "deepHit",
    "deepKept",
    "cappedKept",
    "cbKept",
    "typedFnThen",
    "typedFnElse",
    "restHit",
    "restKept",
  ]) {
    expect({ fn, marked: settle(fn) !== undefined }).toEqual({ fn, marked: false });
  }
});

test("a row end does not run on its own lines, in the part of its function a cut arm holds", () => {
  const marks = markedEnds(placed.pruned, rows);
  const key = (fn: string) => `packages/envoy-client/src/fixture-settle.ts#${fn}`;
  expect(marks[key("send")]?.[id("bin/w.ts")]).toMatchObject({
    program_settled: true,
    lines: [4],
    branch: { line: 3 },
  });
  expect(marks[key("getOnly")]?.[id("bin/w.ts")]?.settled_why).toContain(decided);
  expect(marks[key("getOnly")]?.[id("bin/w.ts")]?.lines).toBeUndefined();
  expect(placed.pruned[key("sendOther")]?.[id("bin/w.ts")]?.ranges).toHaveLength(1);
  expect(marks[key("sendOther")]).toBeUndefined();
  expect(marks["packages/r/src/settle.ts#inKept"]).toBeUndefined();
  const two = marks[key("twoCuts")]?.[id("bin/w.ts")];
  expect(two).toMatchObject({ program_settled: true, lines: [14, 15], branch: { line: 14 } });
  expect(two?.settled_why).toMatch(
    /^line 14: runs in this program only through the arm of the branch on a at \S+:14, .*; line 15: runs in this program only through the arm of the branch on b at \S+:15, /
  );
});

test("a callback stored in a collection no code the program runs takes values out of does not run", () => {
  expect(settle("storedKept")).toMatchObject({ branch: { line: 142 }, set_at: { line: 140 } });
  expect(settle("storedKept")?.settled_why).toContain(
    "the callback stored in kept at packages/r/src/settle.ts:140, which no code this program runs takes back out (the code at packages/r/src/settle.ts:142"
  );
  expect(settle("neverLeaf")).toMatchObject({ branch: { line: 382 }, set_at: { line: 382 } });
  expect(settle("neverLeaf")?.settled_why).toContain(
    "the callback stored in never at packages/r/src/settle.ts:382, which no code this program runs takes back out"
  );
  expect(settle("neverLeaf")?.settled_why).not.toContain("the code at");
  expect(settle("refStored")?.settled_why).toContain(unreached);
  expect(settle("namedLeaf")?.settled_why).toContain(unreached);
  expect(settle("takenHit")).toBeUndefined();
  expect(settle("paramStoredHit")).toBeUndefined();
});

test("a method called through a Pick of an object literal's type runs that literal's member", () => {
  expect(at("bin/z.ts", "pickedHit")).toEqual([id("bin/z.ts")]);
  expect(at("bin/z.ts", "pickedMiss")).toEqual([]);
});

test("a function the library passes to a callback (a promise's reject) runs no kept function", () => {
  expect(at("bin/y.ts", "promiseMiss")).toEqual([]);
  expect(at("bin/y.ts", "elementHit")).toEqual([id("bin/y.ts")]);
  expect(at("bin/y.ts", "runnerHit")).toEqual([id("bin/y.ts")]);
});

test("a destructured member whose type says it is not a function runs no method", () => {
  expect(at("bin/z.ts", "destructuredMiss")).toEqual([]);
});

test("a kept function runs through a function type only when it takes what that type passes", () => {
  expect(at("bin/z.ts", "objectParamMiss")).toEqual([]);
  expect(at("bin/z.ts", "unknownParamMiss")).toEqual([]);
});

test("every function has a key, named as rows name their ends", () => {
  expect(
    Object.keys(placed.by_function)
      .filter((key) => key.startsWith("packages/r/src/client.ts#"))
      .sort()
  ).toEqual(
    ["<module>", "createClient", "read", "write"]
      .map((fn) => `packages/r/src/client.ts#${fn}`)
      .sort()
  );
  expect(placed.counts.function_key_collisions).toBe(0);
  expect(placed.counts.functions).toBe(Object.keys(placed.by_function).length);
});
