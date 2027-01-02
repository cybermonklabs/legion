import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { type ReactNode, useEffect, useRef } from "react";
import { BrowserRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { PlaceAfterBack, theReaderCameBack } from "./PlaceAfterBack";

interface DrawnLine {
  readonly height: number;
  readonly name: string;
  readonly named?: false;
}

const WINDOW = 800;
const START = { address: window.location.href, state: window.history.state as unknown };

let pages: Record<string, readonly DrawnLine[]>;
let scrolled: number;
let sizes: ResizeControl;
let go: NavigateFunction;
let restore: (() => void)[];

function drawnLines(): HTMLElement[] {
  return [...document.querySelectorAll<HTMLElement>("main p")];
}

function heightOf(drawn: readonly HTMLElement[]): number {
  return drawn.reduce((sum, { dataset }) => sum + Number(dataset.height), 0);
}

function pageHeight(): number {
  return Math.max(WINDOW, heightOf(drawnLines()));
}

function scrollTo(top: number): void {
  scrolled = Math.min(Math.max(top, 0), pageHeight() - WINDOW);
}

function boxOf(line: HTMLElement): DOMRect {
  const drawn = drawnLines();
  return new DOMRect(
    0,
    heightOf(drawn.slice(0, drawn.indexOf(line))) - scrolled,
    800,
    Number(line.dataset.height)
  );
}

function topOf(name: string): number {
  return view.getByText(name, { exact: true }).getBoundingClientRect().top;
}

function lines(of: string, count: number, height = 100): DrawnLine[] {
  return Array.from({ length: count }, (_, at) => ({ height, name: `${of} ${at + 1}` }));
}

function Shell(): ReactNode {
  const { pathname } = useLocation();
  const main = useRef<HTMLElement>(null);
  const navigate = useNavigate();
  useEffect(() => {
    go = navigate;
  }, [navigate]);
  return (
    <>
      <main
        ref={(element) => {
          main.current = element;
          if (element === null) return;
          element.getBoundingClientRect = () => new DOMRect(0, -scrolled, 800, pageHeight());
        }}
      >
        {(pages[pathname] ?? []).map(({ height, name, named }) => (
          <p
            data-height={height}
            key={name}
            ref={(element) => {
              if (element === null) return;
              element.getBoundingClientRect = () => boxOf(element);
              element.getClientRects = () => [boxOf(element)] as unknown as DOMRectList;
            }}
            {...(named === false ? {} : { [BLOCK_ID_ATTRIBUTE]: name })}
          >
            {name}
          </p>
        ))}
      </main>
      <PlaceAfterBack main={main} pathname={pathname} />
    </>
  );
}

let view: ReturnType<typeof render>;

function shell(): ReactNode {
  return (
    <BrowserRouter>
      <Shell />
    </BrowserRouter>
  );
}

function open(address: string): void {
  window.history.replaceState(null, "", address);
  view = render(shell());
}

async function draw(page: string, drawn: readonly DrawnLine[]): Promise<void> {
  pages[page] = drawn;
  view.rerender(shell());
  sizes.resize();
  await afterFrameAndTasks();
}

async function visit(address: string): Promise<void> {
  await act(async () => go(address));
  scrollTo(0);
}

async function traverse(by: 1 | -1, to: string): Promise<void> {
  await act(async () => window.history.go(by));
  await waitFor(() => expect(window.location.pathname).toBe(to));
  await afterFrameAndTasks();
}

beforeEach(() => {
  scrolled = 0;
  pages = { "/inbox": lines("Ask", 2), "/spec": lines("Line", 30) };
  sizes = installResizeObserver();
  const root = document.documentElement;
  const height = Object.getOwnPropertyDescriptor(root, "scrollHeight");
  const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  Object.defineProperty(root, "scrollHeight", { configurable: true, get: pageHeight });
  Object.defineProperty(window, "innerHeight", { configurable: true, get: () => WINDOW });
  Object.defineProperty(window, "scrollY", {
    configurable: true,
    get: () => {
      scrollTo(scrolled);
      return scrolled;
    },
  });
  const putBack = (target: object, name: string, property: PropertyDescriptor | undefined) => {
    if (property === undefined) Reflect.deleteProperty(target, name);
    else Object.defineProperty(target, name, property);
  };
  const jumps = spyOn(window, "scrollTo").mockImplementation((to?: number | ScrollToOptions) => {
    if (typeof to === "object") scrollTo(to.top ?? scrolled);
  });
  const steps = spyOn(window, "scrollBy").mockImplementation(
    (_across?: number | ScrollToOptions, down?: number) => scrollTo(scrolled + (down ?? 0))
  );
  restore = [
    () => jumps.mockRestore(),
    () => steps.mockRestore(),
    () => putBack(root, "scrollHeight", height),
    () => putBack(window, "innerHeight", innerHeight),
    () => putBack(window, "scrollY", scrollY),
  ];
});

afterEach(() => {
  cleanup();
  for (const each of restore) each();
  sizes.restore();
  window.history.replaceState(START.state, "", START.address);
});

test("Back returns to the line that was read when the text comes in parts, above what the page already draws", async () => {
  const text = lines("Line", 30);
  const cards = lines("Card", 12);
  pages["/spec"] = [...text, ...cards];
  open("/spec");
  scrollTo(1230);
  expect(topOf("Line 13")).toBe(-30);
  await visit("/inbox");
  pages["/spec"] = cards;
  await traverse(-1, "/spec");
  await draw("/spec", [...text.slice(0, 10), ...cards]);
  await draw("/spec", [...text, ...cards]);
  expect(topOf("Line 13")).toBe(-30);
  expect(theReaderCameBack()).toBe(true);
});

test("Back returns to the line that was read when the text above it grew while the reader was away", async () => {
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  pages["/spec"] = [];
  await traverse(-1, "/spec");
  await draw("/spec", [...lines("New line", 4), ...lines("Line", 30)]);
  expect(topOf("Line 13")).toBe(-30);
});

test("Back returns to the same scroll where no line has a name, and text that comes after that does not pull the page back", async () => {
  const cards = lines("Card", 30).map((line): DrawnLine => ({ ...line, named: false }));
  pages["/spec"] = cards;
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  pages["/spec"] = [];
  await traverse(-1, "/spec");
  await draw("/spec", cards.slice(0, 15));
  expect(scrolled).toBe(700);
  await draw("/spec", cards);
  expect(scrolled).toBe(1230);
  scrolled += 100;
  await draw("/spec", [{ height: 100, name: "New card", named: false }, ...cards]);
  expect(scrolled).toBe(1330);
});

test("a reader who scrolls while the text comes stays where they scrolled to", async () => {
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  pages["/spec"] = lines("Line", 9);
  await traverse(-1, "/spec");
  window.dispatchEvent(new Event("wheel"));
  scrollTo(40);
  await draw("/spec", lines("Line", 30));
  expect(scrolled).toBe(40);
});

test("a reader who pressed something after the line came back stays where the press took them", async () => {
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  await traverse(-1, "/spec");
  expect(topOf("Line 13")).toBe(-30);
  window.dispatchEvent(new Event("pointerdown"));
  window.dispatchEvent(new Event("pointerup"));
  scrollTo(40);
  await draw("/spec", lines("Line", 31));
  expect(scrolled).toBe(40);
});

test("a press before the text came does not lose the line", async () => {
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  pages["/spec"] = [];
  await traverse(-1, "/spec");
  window.dispatchEvent(new Event("pointerdown"));
  window.dispatchEvent(new Event("pointerup"));
  await draw("/spec", lines("Line", 30));
  expect(topOf("Line 13")).toBe(-30);
});

test("a page that is left before its text came keeps the line of the visit before", async () => {
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  pages["/spec"] = [];
  await traverse(-1, "/spec");
  await traverse(1, "/inbox");
  await traverse(-1, "/spec");
  await draw("/spec", lines("Line", 30));
  expect(topOf("Line 13")).toBe(-30);
});

test("a link to a page that was left opens it at its top", async () => {
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  await visit("/spec");
  await draw("/spec", lines("Line", 31));
  expect(scrolled).toBe(0);
  expect(theReaderCameBack()).toBe(false);
});

test("Back to another part of the same page leaves the scroll to the page", async () => {
  open("/spec");
  scrollTo(1230);
  await visit("/inbox");
  await traverse(-1, "/spec");
  await visit("/spec?task=t2");
  scrollTo(300);
  await act(async () => window.history.back());
  await waitFor(() => expect(window.location.search).toBe(""));
  await draw("/spec", lines("Line", 31));
  expect(scrolled).toBe(300);
  expect(theReaderCameBack()).toBe(false);
});

test("a link to the address the reader came back to is followed", async () => {
  open("/spec");
  await visit("/spec?task=t2");
  await visit("/inbox");
  await traverse(-1, "/spec");
  expect(theReaderCameBack()).toBe(true);
  await act(async () => go("/spec?task=t2", { replace: true }));
  expect(theReaderCameBack()).toBe(false);
});
