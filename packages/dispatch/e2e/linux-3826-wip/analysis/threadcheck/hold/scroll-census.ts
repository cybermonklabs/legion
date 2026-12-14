// Runs installScrollCensus's in-page code, as written in the reply-pairs file (lines 270-381),
// under happy-dom on a stub Inbox pane, then scrolls it the ways an app can and prints the record.
import { readFileSync } from "node:fs";
import { Window } from "happy-dom";

const lines = readFileSync(
  "/legion/workspaces/cybermonklabs/legion/linux-3826/packages/dispatch/e2e/inbox-thread-reply-pairs.ts",
  "utf8"
).split("\n");
const start = lines.findIndex((line, index) => index > 262 && line === "      page.evaluate(() => {");
const end = lines.findIndex((line, index) => index > start && line === "      })");
const body = lines
  .slice(start, end + 1)
  .join("\n")
  .replace("page.evaluate(", "")
  .replace(/\)\s*$/, "");
const window = new Window({ url: "http://127.0.0.1/" });
Object.assign(globalThis, {
  window,
  document: window.document,
  Element: window.Element,
  Event: window.Event,
});
window.document.body.innerHTML = `<div data-testid="inbox-pane"><div data-inbox-pane-scroller style="height:300px;overflow:auto">
  <div data-inbox-thread-turn="root">root</div><div data-inbox-thread-turn="first-unread">first unread</div>
  <div data-inbox-thread-turn="last"><span id="inner">last</span></div></div></div><div id="outside">outside</div>`;
const transpiler = new Bun.Transpiler({ loader: "ts" });
eval(transpiler.transformSync(`globalThis.__install = ${body};`));
(Reflect.get(globalThis, "__install") as () => void)();
const census = Reflect.get(window, "__scrollCensus") as {
  census: Record<string, unknown[]>;
  sample: () => unknown;
  stop: () => void;
};
const scroller = window.document.querySelector("[data-inbox-pane-scroller]") as unknown as Element;
const last = window.document.querySelector('[data-inbox-thread-turn="last"]') as unknown as Element;
const inner = window.document.getElementById("inner") as unknown as Element;
const outside = window.document.getElementById("outside") as unknown as Element;
function placeAtFirstUnread() {
  scroller.scrollTop = 40;
}
inner.scrollIntoView({ block: "start" });
placeAtFirstUnread();
scroller.scrollTo({ top: 10 });
outside.scrollIntoView();
scroller.dispatchEvent(new window.Event("scroll"));
const witness = { read: () => ({ matches: false }) };
Object.assign(window, { __paintWitness: witness });
const read = witness.read;
witness.read = () => {
  (census.census.frames as unknown[]).push(census.sample());
  return read();
};
witness.read();
witness.read();
census.stop();
scroller.scrollTop = 99;
console.log("installed:", JSON.stringify(census.census.installed));
console.log("frames:", census.census.frames.length, JSON.stringify(census.census.frames[0]));
console.log("scrolls:", JSON.stringify(census.census.scrolls));
for (const call of census.census.calls as { method: string; target: string; args: string; stack: string[] }[])
  console.log(`call ${call.method} on ${call.target} args ${call.args} caller: ${call.stack[0]}`);
console.log("restored scrollTop setter records nothing more:", census.census.calls.length);
console.log("restored scrollIntoView:", Reflect.get(window.Element.prototype, "scrollIntoView").name);
void last;
