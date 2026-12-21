import "./consumer.css";

import { type ComponentType, StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";

/** A page of the consumer: `pages/<task>.tsx`, which each task adds, exporting its title and its
 *  page. The page list is the directory, so no two tasks edit one file here. */
interface ConsumerPage {
  readonly title: string;
  readonly Page: ComponentType;
}

const PAGES = Object.entries(import.meta.glob<ConsumerPage>("./pages/*.tsx", { eager: true }))
  .map(([path, page]) => ({ id: path.replace(/^\.\/pages\/|\.tsx$/g, ""), ...page }))
  .sort((a, b) => a.title.localeCompare(b.title));

function currentId(): string {
  return window.location.hash.slice(1) || (PAGES[0]?.id ?? "");
}

/** The schemes the switch offers: the browser's, as Dispatch follows it, or one held. */
const SCHEMES = [
  ["browser", "As the browser"],
  ["light", "Light"],
  ["dark", "Dark"],
] as const;
type Scheme = (typeof SCHEMES)[number][0];

/** Each dark block's own condition, kept the first time the switch rewrites it. */
const conditions = new WeakMap<CSSMediaRule, string>();

/** The page's dark blocks: each `@media (prefers-color-scheme: dark)` of its stylesheets, the
 *  theme's among them, at any depth. */
function darkBlocks(rules: CSSRuleList): CSSMediaRule[] {
  return [...rules].flatMap((rule) => {
    if (
      rule instanceof CSSMediaRule &&
      /prefers-color-scheme:\s*dark/.test(conditions.get(rule) ?? rule.media.mediaText)
    ) {
      return [rule];
    }
    return rule instanceof CSSGroupingRule ? darkBlocks(rule.cssRules) : [];
  });
}

/** Draws `scheme` with the theme's own dark mechanism: each dark block applies under its own
 *  condition, always or never. The theme file stays as Dispatch will import it. */
function drawScheme(scheme: Scheme): void {
  for (const sheet of document.styleSheets) {
    for (const block of darkBlocks(sheet.cssRules)) {
      const own = conditions.get(block) ?? block.media.mediaText;
      conditions.set(block, own);
      block.media.mediaText = { browser: own, light: "not all", dark: "all" }[scheme];
    }
  }
  document.documentElement.style.colorScheme = scheme === "browser" ? "" : scheme;
}

function SchemeSwitch() {
  const [scheme, setScheme] = useState<Scheme>("browser");
  useEffect(() => drawScheme(scheme), [scheme]);
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="font-semibold">Scheme</legend>
      {SCHEMES.map(([value, label]) => (
        <label className="flex items-center gap-2" key={value}>
          <input
            checked={scheme === value}
            name="scheme"
            onChange={() => setScheme(value)}
            type="radio"
            value={value}
          />
          {label}
        </label>
      ))}
    </fieldset>
  );
}

function App() {
  const [id, setId] = useState(currentId);
  useEffect(() => {
    const follow = () => setId(currentId());
    window.addEventListener("hashchange", follow);
    return () => window.removeEventListener("hashchange", follow);
  }, []);
  const page = PAGES.find((each) => each.id === id);
  return (
    <div className="flex min-h-screen gap-8 p-6 text-sm">
      <div className="flex shrink-0 flex-col gap-6">
        <SchemeSwitch />
        <nav aria-label="Pages">
          <ul className="flex flex-col gap-2">
            {PAGES.map((each) => (
              <li key={each.id}>
                <a
                  aria-current={each.id === id ? "page" : undefined}
                  className="rounded-md px-2 text-accent underline"
                  data-design-focus=""
                  href={`#${each.id}`}
                >
                  {each.title}
                </a>
              </li>
            ))}
          </ul>
        </nav>
      </div>
      <main className="min-w-0 flex-1">{page ? <page.Page /> : <p>No page named {id}.</p>}</main>
    </div>
  );
}

const root = document.getElementById("root");
if (root === null) throw new Error("index.html holds no #root");
createRoot(root).render(
  <StrictMode>
    <App />
  </StrictMode>
);
