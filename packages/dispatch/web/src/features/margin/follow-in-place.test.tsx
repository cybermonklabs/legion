import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import { type ReactNode, useContext, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  Link,
  MemoryRouter,
  type Navigator,
  UNSAFE_NavigationContext,
  useLocation,
  useNavigate,
} from "react-router-dom";

import { setDispatchOrigins } from "../../api/origins";
import {
  type MarginDrawer,
  MarginSlotProvider,
  useFillMarginSlot,
} from "../issue-page/margin-slot";
import { KeepNewIssuePage } from "../issue-page/new-page-parameter";
import { Margin } from "./Margin";
import { MarginProvider } from "./margin-context";
import { issue, PHONE_WIDTH, stubViewport } from "./margin-fixture";

const testWindow = window as unknown as HappyDOMWindow;

const START = `/issues/${issue.key}/conversation`;
const TARGET = `/issues/${issue.key}/artifacts/notes-md`;
const OTHER_ORIGIN = "https://external.example.test";
const SERVED_ORIGIN = "https://served.example.test";
const FORMER_ORIGIN = "https://former.example.test";

interface RecordedMove {
  readonly kind: "push" | "replace";
  readonly state: unknown;
  readonly to: string;
}

/** Wraps the router's navigator so each `push` and `replace` is counted and inspected, proving a
 *  router `<Link>` press or a `?issue_page=new` press navigates once and keeps its own state. */
function SpyNavigator({
  children,
  moves,
}: {
  children: ReactNode;
  moves: RecordedMove[];
}): ReactNode {
  const outer = useContext(UNSAFE_NavigationContext);
  const context = useMemo(() => {
    const wrapped: Navigator = {
      ...outer.navigator,
      push: (to, state, options) => {
        moves.push({
          kind: "push",
          state,
          to:
            typeof to === "string" ? to : `${to.pathname ?? ""}${to.search ?? ""}${to.hash ?? ""}`,
        });
        outer.navigator.push(to, state, options);
      },
      replace: (to, state, options) => {
        moves.push({
          kind: "replace",
          state,
          to:
            typeof to === "string" ? to : `${to.pathname ?? ""}${to.search ?? ""}${to.hash ?? ""}`,
        });
        outer.navigator.replace(to, state, options);
      },
    };
    return { ...outer, navigator: wrapped };
  }, [moves, outer]);
  return (
    <UNSAFE_NavigationContext.Provider value={context}>
      {children}
    </UNSAFE_NavigationContext.Provider>
  );
}

/** Supplies the open Details drawer to `Margin`, mirroring the new issue page's shell. */
function OpenDetails({ children }: { children: ReactNode }): ReactNode {
  const [open, setOpen] = useState(true);
  const drawer = useMemo<MarginDrawer>(() => ({ open, setOpen, setPage: () => {} }), [open]);
  return (
    <MarginSlotProvider drawer={drawer}>
      <FillNothing />
      {children}
    </MarginSlotProvider>
  );
}

function FillNothing(): null {
  useFillMarginSlot(useMemo(() => () => null, []));
  return null;
}

/** Displays the router's current location and offers a Back button for replace-vs-push checks. */
function Where(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output aria-label="Address">{`${pathname}${search}${hash}`}</output>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
    </>
  );
}

/** A capture-phase listener on the box around `children` that removes the clicked element from
 *  the DOM during capture, reproducing a link leaving the page as it is pressed before bubble
 *  listeners run. */
function DetachOnCapture({ children }: { children: ReactNode }): ReactNode {
  const host = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const element = host.current;
    if (element === null) return;
    const detach = (event: MouseEvent) => {
      // Snapshot the browser's fixed path before detaching: happy-dom otherwise reads live
      // ancestors on later `composedPath()` calls (`new-page-parameter.test.tsx`'s `pressOn`).
      event.composedPath();
      if (event.target instanceof Element) event.target.remove();
    };
    element.addEventListener("click", detach, true);
    return () => element.removeEventListener("click", detach, true);
  }, []);
  return <div ref={host}>{children}</div>;
}

function detailsClient(): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(["issue", issue.key], issue);
  queryClient.setQueryData(["inbox"], []);
  queryClient.setQueryData(["asks", issue.key], []);
  queryClient.setQueryData(["user-state"], {});
  queryClient.setQueryData(["comments", issue.key], []);
  queryClient.setQueryData(["whoami"], { authenticated: true, user: { login: "alice" } });
  return queryClient;
}

interface MountedDetails {
  readonly details: HTMLElement;
  readonly moves: RecordedMove[];
  readonly view: RenderResult;
}

async function mountDetails({
  before = [],
  content,
  initial = START,
  outside,
  withParameter = false,
}: {
  before?: readonly string[];
  content: ReactNode;
  initial?: string;
  outside?: ReactNode;
  withParameter?: boolean;
}): Promise<MountedDetails> {
  const moves: RecordedMove[] = [];
  const client = detailsClient();
  const tree = (target: Element | null) => {
    const inner = (
      <SpyNavigator moves={moves}>
        <QueryClientProvider client={client}>
          <MarginProvider>
            <Where />
            {outside}
            <OpenDetails>
              <Margin />
            </OpenDetails>
            {target === null ? null : createPortal(content, target)}
          </MarginProvider>
        </QueryClientProvider>
      </SpyNavigator>
    );
    return (
      <MemoryRouter initialEntries={[...before, initial]}>
        {withParameter ? <KeepNewIssuePage>{inner}</KeepNewIssuePage> : inner}
      </MemoryRouter>
    );
  };
  const view = render(tree(null));
  const details = await screen.findByTestId("desktop-margin-shell");
  await waitFor(() => expect(details.hasAttribute("hidden")).toBe(false));
  view.rerender(tree(details));
  return { details, moves, view };
}

/** Dispatches a real DOM `click` on `target` and returns whether the click was left to the
 *  browser (`true` = unprevented by any app handler, `false` = prevented and followed in place).
 *  Caches `composedPath()` on first read (as real browsers fix it at dispatch time; happy-dom
 *  otherwise re-reads live ancestors after a capture handler detaches the target) and prevents
 *  default after all listeners have run so happy-dom does not attempt a network fetch. */
function dispatchClick(target: Element, init: MouseEventInit = {}): boolean {
  const event = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true, ...init });
  const read = event.composedPath.bind(event);
  let path: EventTarget[] | undefined;
  event.composedPath = () => {
    path ??= read();
    return path;
  };
  let leftToBrowser = false;
  const stop = (heard: Event) => {
    leftToBrowser = !heard.defaultPrevented;
    heard.preventDefault();
  };
  document.addEventListener("click", stop);
  try {
    act(() => {
      target.dispatchEvent(event);
    });
  } finally {
    document.removeEventListener("click", stop);
  }
  return leftToBrowser;
}

function address(): string | null {
  return screen.getByRole("status", { name: "Address" }).textContent;
}

let urlBefore = "about:blank";

beforeEach(() => {
  urlBefore = window.location.href;
  testWindow.happyDOM.setURL(`${SERVED_ORIGIN}${START}`);
  setDispatchOrigins([SERVED_ORIGIN, FORMER_ORIGIN]);
});

afterEach(() => {
  testWindow.happyDOM.setURL(urlBefore);
  setDispatchOrigins([]);
});

test("a link in Details' markdown is followed in place without loading the page again", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    content: (
      <div
        data-node-words=""
        // biome-ignore lint/security/noDangerouslySetInnerHtml: simulates HTML painted by MarkdownBody
        dangerouslySetInnerHTML={{
          __html: `<p>See <a href="${TARGET}"><span>the measurements</span></a>.</p>`,
        }}
      />
    ),
  });
  try {
    const link = details.querySelector("a[href]");
    if (link === null) throw new Error("markdown link was not rendered");
    const span = link.querySelector("span");
    if (span === null) throw new Error("inner span was not rendered");
    expect(dispatchClick(span), "the click on Details' markdown link was left to the browser").toBe(
      false
    );
    expect(address()).toBe(TARGET);
    expect(moves).toEqual([{ kind: "push", state: undefined, to: TARGET }]);
  } finally {
    view.unmount();
    restore();
  }
});

test("a link in Details that leaves the page as it is pressed is still followed in place", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    content: (
      <DetachOnCapture>
        <a href={TARGET}>
          <span>detached notes</span>
        </a>
      </DetachOnCapture>
    ),
  });
  try {
    const span = details.querySelector("a[href] span");
    if (span === null) throw new Error("inner span was not rendered");
    expect(dispatchClick(span), "a link detached during capture was left to the browser").toBe(
      false
    );
    expect(span.isConnected).toBe(false);
    expect(address()).toBe(TARGET);
    expect(moves).toEqual([{ kind: "push", state: undefined, to: TARGET }]);
  } finally {
    view.unmount();
    restore();
  }
});

const LEFT_TO_BROWSER: readonly {
  readonly click?: MouseEventInit;
  readonly href?: string;
  readonly link?: Record<string, string>;
  readonly what: string;
}[] = [
  { click: { metaKey: true }, what: "a click with Meta held" },
  { click: { ctrlKey: true }, what: "a click with Ctrl held" },
  { click: { shiftKey: true }, what: "a click with Shift held" },
  { click: { altKey: true }, what: "a click with Alt held" },
  { click: { button: 1 }, what: "a middle-button click" },
  { link: { target: "_blank" }, what: "a link with a target attribute" },
  { link: { download: "" }, what: "a download link" },
  { href: `${OTHER_ORIGIN}/issues/${issue.key}`, what: "a link to another origin" },
  { href: "/api/v1/issues", what: "a SERVER_ROOT /api path" },
  { href: "/v1/issues", what: "a SERVER_ROOT /v1 path" },
  { href: "/auth/login", what: "a SERVER_ROOT /auth path" },
  { href: "/ws/live", what: "a SERVER_ROOT /ws path" },
  { href: "/healthz", what: "a SERVER_ROOT /healthz path" },
  { href: "/assets/app.js", what: "a SERVER_ROOT /assets path" },
  { href: `blob:${SERVED_ORIGIN}/7d1c0e2a-blob`, what: "a blob: URL of the page's origin" },
  {
    href: `${SERVED_ORIGIN}//external.example.test/issues`,
    what: "a link whose path starts with //",
  },
];

for (const { click, href = TARGET, link, what } of LEFT_TO_BROWSER) {
  test(`${what} inside Details is left to the browser`, async () => {
    const restore = stubViewport(PHONE_WIDTH);
    const { details, moves, view } = await mountDetails({
      content: (
        <a href={href} {...link}>
          Link under test
        </a>
      ),
    });
    try {
      const anchor = details.querySelector("a[href]");
      if (anchor === null) throw new Error("link under test was not rendered");
      expect(
        dispatchClick(anchor, click),
        `${what} was intercepted instead of left to the browser`
      ).toBe(true);
      expect(address()).toBe(START);
      expect(moves).toEqual([]);
    } finally {
      view.unmount();
      restore();
    }
  });
}

test("a link whose href the URL parser refuses throws nothing and is left to the browser", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    content: <a href="http://[x">Unparsed link</a>,
  });
  const thrown: unknown[] = [];
  const heard = (event: ErrorEvent) => thrown.push(event.error);
  window.addEventListener("error", heard);
  try {
    const link = details.querySelector("a[href]");
    if (link === null) throw new Error("unparsed link was not rendered");
    expect(dispatchClick(link), "the unparsed link was intercepted").toBe(true);
    expect(thrown, "a listener threw on the unparsed href").toEqual([]);
    expect(address()).toBe(START);
    expect(moves).toEqual([]);
  } finally {
    window.removeEventListener("error", heard);
    view.unmount();
    restore();
  }
});

test("a router Link inside Details is followed once with its own state", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    content: (
      <Link state={{ origin: "router-link" }} to={TARGET}>
        Router link
      </Link>
    ),
  });
  try {
    const link = details.querySelector("a[href]");
    if (link === null) throw new Error("router Link was not rendered");
    expect(dispatchClick(link), "router Link click was not prevented").toBe(false);
    expect(address()).toBe(TARGET);
    expect(moves).toEqual([{ kind: "push", state: { origin: "router-link" }, to: TARGET }]);
  } finally {
    view.unmount();
    restore();
  }
});

test("a link in Details to the current address replaces the entry rather than pushing", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    before: ["/inbox"],
    content: <a href={START}>Same address</a>,
  });
  try {
    const link = details.querySelector("a[href]");
    if (link === null) throw new Error("same-address link was not rendered");
    expect(dispatchClick(link)).toBe(false);
    expect(moves).toEqual([{ kind: "replace", state: undefined, to: START }]);
    act(() => {
      screen.getByRole("button", { name: "Back" }).click();
    });
    expect(address()).toBe("/inbox");
  } finally {
    view.unmount();
    restore();
  }
});

test("a link in Details at a former Dispatch origin is followed on this origin", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    content: <a href={`${FORMER_ORIGIN}${TARGET}?tab=1#top`}>Former origin link</a>,
  });
  try {
    const link = details.querySelector("a[href]");
    if (link === null) throw new Error("former-origin link was not rendered");
    expect(dispatchClick(link)).toBe(false);
    expect(address()).toBe(`${TARGET}?tab=1#top`);
    expect(moves).toEqual([{ kind: "push", state: undefined, to: `${TARGET}?tab=1#top` }]);
  } finally {
    view.unmount();
    restore();
  }
});

test("under ?issue_page=new, a markdown link inside Details is followed once with the parameter kept", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    content: <a href={TARGET}>Notes under parameter</a>,
    initial: `${START}?issue_page=new`,
    withParameter: true,
  });
  try {
    const link = details.querySelector("a[href]");
    if (link === null) throw new Error("parameter link was not rendered");
    expect(dispatchClick(link)).toBe(false);
    expect(address()).toBe(`${TARGET}?issue_page=new`);
    expect(moves).toHaveLength(1);
  } finally {
    view.unmount();
    restore();
  }
});

test("a plain link outside Details and a link inside an inner modal dialog are left to the browser", async () => {
  const restore = stubViewport(PHONE_WIDTH);
  const { details, moves, view } = await mountDetails({
    content: (
      <section aria-label="Thread" aria-modal="true" role="dialog">
        <a href={TARGET}>Inside modal dialog</a>
      </section>
    ),
    outside: <a href={TARGET}>Outside Details</a>,
  });
  try {
    const modalLink = details.querySelector("section[role='dialog'] a[href]");
    const outsideLink = screen.getByRole("link", { name: "Outside Details" });
    if (modalLink === null) throw new Error("modal dialog link was not rendered");
    expect(dispatchClick(modalLink), "link inside inner modal dialog was intercepted").toBe(true);
    expect(dispatchClick(outsideLink), "link outside Details was intercepted").toBe(true);
    expect(address()).toBe(START);
    expect(moves).toEqual([]);
  } finally {
    view.unmount();
    restore();
  }
});
