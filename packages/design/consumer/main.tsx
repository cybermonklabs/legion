import "./consumer.css";

import { Radio, RadioGroup } from "@legion/design/ui";
import { type ComponentType, StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";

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

const SCHEMES = [
  ["browser", "As the browser"],
  ["light", "Light"],
  ["dark", "Dark"],
] as const;
type Scheme = (typeof SCHEMES)[number][0];

const conditions = new WeakMap<CSSMediaRule, string>();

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
    <RadioGroup<Scheme> label="Scheme" onValueChange={setScheme} value={scheme}>
      {SCHEMES.map(([value, label]) => (
        <Radio key={value} label={label} value={value} />
      ))}
    </RadioGroup>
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
    <div className="flex min-h-screen flex-col gap-8 p-6 text-sm md:flex-row">
      <div className="flex shrink-0 flex-col gap-6">
        <SchemeSwitch />
        <nav aria-label="Pages">
          <ul className="flex flex-col gap-2">
            {PAGES.map((each) => (
              <li key={each.id}>
                <a
                  aria-current={each.id === id ? "page" : undefined}
                  className="rounded-md px-2 text-text underline"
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
