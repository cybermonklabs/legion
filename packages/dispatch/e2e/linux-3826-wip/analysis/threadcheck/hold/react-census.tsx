// Runs installReactCommitCensus's init script, as written in the reply-pairs file, before React
// 19's production react-dom loads under happy-dom, renders a small tree with a keyed list, a memo
// component and local state, and prints what the census records for each commit.
import { readFileSync } from "node:fs";
import { Window } from "happy-dom";

const source = readFileSync(
  "/legion/workspaces/cybermonklabs/legion/linux-3826/packages/dispatch/e2e/inbox-thread-reply-pairs.ts",
  "utf8"
);
const scriptText =
  /async function installReactCommitCensus\(page: Page\): Promise<void> \{\n {2}await page\.addInitScript\(([\s\S]*?)\);\n\}/.exec(
    source
  )?.[1];
if (scriptText === undefined) throw new Error("the React census source was not found");
const window = new Window({ url: "http://127.0.0.1/" });
Object.assign(globalThis, { window, document: window.document });
const transpiler = new Bun.Transpiler({ loader: "ts" });
eval(transpiler.transformSync(`globalThis.__script = ${scriptText};`));
(Reflect.get(globalThis, "__script") as () => void)();
// The init script defined the hook on `window`; production react-dom reads the global.
Object.assign(globalThis, {
  __REACT_DEVTOOLS_GLOBAL_HOOK__: Reflect.get(window, "__REACT_DEVTOOLS_GLOBAL_HOOK__"),
});
process.env.NODE_ENV = "production";
// react-dom reads the DevTools hook when its module first runs, so it loads only after the hook.
const React = await import("react");
const { createRoot } = await import("react-dom/client");
const { flushSync } = await import("react-dom");
const census = Reflect.get(window, "__reactCommits") as {
  start: () => void;
  read: () => { types: { name: string; source: string }[]; commits: { unmounted: number; total: number; rendered: [number, string | null, Record<string, unknown>, number][] }[] };
};

function Footer({ askId, selected }: { askId: string; selected: boolean }) {
  return <div data-ask={askId}>{selected ? "selected" : "kept"}</div>;
}
const Quiet = React.memo(function Quiet({ item }: { item: string }) {
  return <p>{item}</p>;
});
let setItem: (item: string) => void = () => undefined;
let setCount: (count: number) => void = () => undefined;
function Pane() {
  const [item, set] = React.useState("ask-1");
  setItem = set;
  return (
    <section>
      {["ask-1", "ask-2", "ask-3"].map((askId) => (
        <Footer askId={askId} key={askId} selected={askId === item} />
      ))}
      <Quiet item="static" />
      <Counter />
    </section>
  );
}
function Counter() {
  const [count, set] = React.useState(0);
  setCount = set;
  return <span>{count}</span>;
}
const container = window.document.createElement("div");
window.document.body.append(container);
const root = createRoot(container as unknown as Element);
census.start();
flushSync(() => root.render(<Pane />));
flushSync(() => setCount(1));
flushSync(() => setItem("ask-2"));
flushSync(() => root.render(<p>gone</p>));
const read = census.read();
const name = (index: number) => read.types[index]?.name;
for (const [index, commit] of read.commits.entries())
  console.log(
    `commit ${index}: total ${commit.total} unmounted ${commit.unmounted}:`,
    commit.rendered.map(([type, key, props, mounted]) => `${name(type)}${key === null ? "" : `#${key}`}${Object.keys(props).length > 0 ? JSON.stringify(props) : ""}${mounted ? "+" : ""}`).join(" ")
  );
console.log("type sources:", read.types.map((type) => `${type.name}: ${type.source.slice(0, 40)}`).join(" | "));
census.start();
flushSync(() => setCount(2));
console.log("restarted:", JSON.stringify(census.read().commits.map((commit) => commit.rendered.map(([type]) => name(type)))));
