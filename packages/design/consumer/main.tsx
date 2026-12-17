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
      <nav aria-label="Pages" className="w-48 shrink-0">
        <ul className="flex flex-col gap-2">
          {PAGES.map((each) => (
            <li key={each.id}>
              <a
                aria-current={each.id === id ? "page" : undefined}
                className="rounded-md px-2 text-accent underline"
                href={`#${each.id}`}
              >
                {each.title}
              </a>
            </li>
          ))}
        </ul>
      </nav>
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
