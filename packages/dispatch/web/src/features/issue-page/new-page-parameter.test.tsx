import { expect, spyOn, test } from "bun:test";
import { act, type RenderResult, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useContext, useEffect, useLayoutEffect, useRef } from "react";
import {
  Link,
  MemoryRouter,
  type NavigateFunction,
  type NavigateOptions,
  type Navigator,
  UNSAFE_NavigationContext,
  useLocation,
  useNavigate,
} from "react-router-dom";
import { THREADS_TAB } from "../refs/page-routes";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { KeepIssueParameter, KeepNewIssuePage } from "./new-page-parameter";

const ACTIVITY = "/issues/CORE-1/activity";

const held: { navigate?: NavigateFunction; navigator?: Navigator } = {};

function Probe(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  const { navigator } = useContext(UNSAFE_NavigationContext);
  useLayoutEffect(() => {
    held.navigate = navigate;
    held.navigator = navigator;
  }, [navigate, navigator]);
  return (
    <>
      <output aria-label="Address">{`${pathname}${search}${hash}`}</output>
      <Link to={ACTIVITY}>Activity</Link>
    </>
  );
}

function drawAt(path: string, words?: ReactNode, before: readonly string[] = []): RenderResult {
  return render(
    <MemoryRouter initialEntries={[...before, path]}>
      <KeepNewIssuePage>
        <Probe />
        {words}
      </KeepNewIssuePage>
    </MemoryRouter>
  );
}

function address(): string | null {
  return screen.getByRole("status", { name: "Address" }).textContent;
}

function activityHref(): string | null {
  return screen.getByRole("link", { name: "Activity" }).getAttribute("href");
}

function move(to: string, options?: NavigateOptions): void {
  const navigate = held.navigate;
  if (navigate === undefined) throw new Error("the probe was not drawn");
  act(() => navigate(to, options));
}

test("from an issue's address with ?issue_page=new, every move to another of its addresses keeps it, and Back finds it", () => {
  const view = drawAt("/issues/CORE-1?issue_page=new");
  try {
    move(ACTIVITY);
    expect(address()).toBe("/issues/CORE-1/activity?issue_page=new");
    move("/issues/CORE-1/collaborators", { replace: true });
    expect(address()).toBe("/issues/CORE-1/collaborators?issue_page=new");
    act(() => held.navigate?.(-1));
    expect(address()).toBe("/issues/CORE-1?issue_page=new");
  } finally {
    view.unmount();
  }
});

test("a move to a thread's address keeps its own parameters and hash and adds the parameter after them", () => {
  const view = drawAt("/issues/CORE-1?issue_page=new");
  try {
    move("/issues/CORE-1/comments/abc?mark=x#b-1");
    expect(address()).toBe("/issues/CORE-1/comments/abc?mark=x&issue_page=new#b-1");
  } finally {
    view.unmount();
  }
});

test("a move to another issue adds nothing, and the links drawn there carry nothing", () => {
  const view = drawAt("/issues/CORE-1?issue_page=new");
  try {
    expect(activityHref()).toBe(`${ACTIVITY}?issue_page=new`);
    move("/issues/CORE-2");
    expect(address()).toBe("/issues/CORE-2");
    expect(activityHref()).toBe(ACTIVITY);
  } finally {
    view.unmount();
  }
});

test("a move to a page that is no issue's adds nothing", () => {
  const view = drawAt("/issues/CORE-1?issue_page=new");
  try {
    expect(activityHref()).toBe(`${ACTIVITY}?issue_page=new`);
    move("/inbox");
    expect(address()).toBe("/inbox");
    expect(activityHref()).toBe(ACTIVITY);
  } finally {
    view.unmount();
  }
});

test("a target that names issue_page itself is left as it names it", () => {
  const view = drawAt("/issues/CORE-1?issue_page=new");
  try {
    expect(activityHref()).toBe(`${ACTIVITY}?issue_page=new`);
    move(`${ACTIVITY}?issue_page=new`);
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
    move("/issues/CORE-1?issue_page=old");
    expect(address()).toBe("/issues/CORE-1?issue_page=old");
    expect(activityHref()).toBe(ACTIVITY);
  } finally {
    view.unmount();
  }
});

const UNOPENED = [
  "/issues/CORE-1",
  "/issues/CORE-1?issue_page=old",
  "/issues/CORE-1?issue_page=",
  "/issues/CORE-1?issue_page=new2",
] as const;

for (const from of UNOPENED) {
  test(`from ${from}, nothing is added until an address carries ?issue_page=new`, () => {
    const view = drawAt(from);
    try {
      expect(activityHref()).toBe(ACTIVITY);
      move(ACTIVITY);
      expect(address()).toBe(ACTIVITY);
      move("/issues/CORE-1?issue_page=new");
      expect(activityHref()).toBe(`${ACTIVITY}?issue_page=new`);
    } finally {
      view.unmount();
    }
  });
}

test("the href of a link drawn at the address carries the parameter, and following the link keeps it", async () => {
  const user = userEvent.setup();
  const view = drawAt("/issues/CORE-1?issue_page=new");
  try {
    expect(activityHref()).toBe(`${ACTIVITY}?issue_page=new`);
    await user.click(screen.getByRole("link", { name: "Activity" }));
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
  } finally {
    view.unmount();
  }
});

test("a link to the address the reader is at adds no history entry, nor does a push there whose target ends in an empty #, where a link to another of the issue's addresses adds one", async () => {
  const user = userEvent.setup();
  const view = drawAt("/issues/CORE-1?issue_page=new");
  try {
    await user.click(screen.getByRole("link", { name: "Activity" }));
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
    act(() => held.navigate?.(-1));
    expect(address(), "the link to another of the issue's addresses added no history entry").toBe(
      "/issues/CORE-1?issue_page=new"
    );
    act(() => held.navigate?.(1));
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);

    await user.click(screen.getByRole("link", { name: "Activity" }));
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
    act(() => held.navigate?.(-1));
    expect(
      address(),
      "the link to the address the reader is at added a history entry, and Back stayed there"
    ).toBe("/issues/CORE-1?issue_page=new");

    const { navigator } = held;
    if (navigator === undefined) throw new Error("the probe was not drawn");
    act(() => held.navigate?.(1));
    act(() => navigator.push(`${ACTIVITY}#`));
    act(() => held.navigate?.(-1));
    expect(
      address(),
      "a push to the address the reader is at, its target ending in an empty #, added a history entry"
    ).toBe("/issues/CORE-1?issue_page=new");
  } finally {
    view.unmount();
  }
});

const OPENED = "/issues/CORE-1?issue_page=new";

function pressOn(target: Element, init: MouseEventInit = {}): boolean {
  const event = new MouseEvent("click", { bubbles: true, cancelable: true, ...init });
  const read = event.composedPath.bind(event);
  let path: EventTarget[] | undefined;
  event.composedPath = () => {
    path ??= read();
    return path;
  };
  let left = false;
  const stop = (heard: Event) => {
    left = !heard.defaultPrevented;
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
  return left;
}

function press(name: string, init: MouseEventInit = {}): boolean {
  return pressOn(screen.getByRole("link", { name }), init);
}

test("a plain click on a rendered link to another of the issue's addresses is followed in place with the parameter, and Back finds the address it was made at", () => {
  const view = drawAt(OPENED, <a href={ACTIVITY}>Words</a>);
  try {
    expect(press("Words"), "the click was left to load the page").toBe(false);
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
    act(() => held.navigate?.(-1));
    expect(address()).toBe(OPENED);
  } finally {
    view.unmount();
  }
});

test("a plain click on a rendered link to the address the reader is at adds no history entry", () => {
  const view = drawAt(OPENED, <a href="/issues/CORE-1">Words</a>, ["/inbox"]);
  try {
    expect(press("Words"), "the click was left to load the page").toBe(false);
    expect(address()).toBe(OPENED);
    act(() => held.navigate?.(-1));
    expect(address(), "the click added a history entry, and Back stayed where it was made").toBe(
      "/inbox"
    );
  } finally {
    view.unmount();
  }
});

test("a plain click on a rendered link to a thread keeps its parameters and hash and adds the parameter after them", () => {
  const view = drawAt(OPENED, <a href="/issues/CORE-1/comments/abc?mark=x#b-1">Words</a>);
  try {
    expect(press("Words"), "the click was left to load the page").toBe(false);
    expect(address()).toBe("/issues/CORE-1/comments/abc?mark=x&issue_page=new#b-1");
  } finally {
    view.unmount();
  }
});

const LEFT_TO_THE_BROWSER: readonly {
  readonly click?: MouseEventInit;
  readonly href?: string;
  readonly link?: {
    readonly "data-dispatch-href"?: string;
    readonly download?: string;
    readonly target?: string;
  };
  readonly what: string;
}[] = [
  { click: { ctrlKey: true }, what: "a click with Control held" },
  { click: { metaKey: true }, what: "a click with Command held" },
  { click: { shiftKey: true }, what: "a click with Shift held" },
  { click: { altKey: true }, what: "a click with Alt held" },
  { click: { button: 1 }, what: "a click of the middle button" },
  { link: { target: "_blank" }, what: "a link to another window" },
  { link: { download: "" }, what: "a link to a download" },
  {
    href: "/issues/CORE-1/artifacts/shot-png?v=1",
    link: {
      "data-dispatch-href": "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1?download=true",
    },
    what: "a link stored at an old download address",
  },
  { href: "http://elsewhere.test/issues/CORE-1/activity", what: "a link to another origin" },
  { href: "/issues/CORE-2", what: "a link to another issue" },
  { href: "/issues/CORE-1/activity?issue_page=old", what: "a link that names issue_page itself" },
];

for (const { click, href = ACTIVITY, link, what } of LEFT_TO_THE_BROWSER) {
  test(`${what} is left to the browser, and the router stays where it is`, () => {
    const view = drawAt(
      OPENED,
      <a href={href} {...link}>
        Words
      </a>
    );
    try {
      expect(press("Words", click), `${what} was followed in place`).toBe(true);
      expect(address()).toBe(OPENED);
    } finally {
      view.unmount();
    }
  });
}

test("a link inside an editable text is left to the editor, and the router stays where it is", () => {
  const view = drawAt(
    OPENED,
    // biome-ignore lint/a11y/useSemanticElements: the case draws the attribute the editor's text carries.
    <div contentEditable role="textbox" suppressContentEditableWarning tabIndex={0}>
      <a href={ACTIVITY}>Words</a>
    </div>
  );
  try {
    expect(press("Words"), "a click on a link in an editable text was followed in place").toBe(
      true
    );
    expect(address()).toBe(OPENED);
  } finally {
    view.unmount();
  }
});

function Detaching({ children }: { children: ReactNode }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const element = box.current;
    if (element === null) return;
    const detach = (event: MouseEvent) => {
      if (event.target instanceof Element) event.target.remove();
    };
    element.addEventListener("click", detach, true);
    return () => element.removeEventListener("click", detach, true);
  }, []);
  return <div ref={box}>{children}</div>;
}

test("a plain click on a link's inner element that a handler detaches before the document hears the press is still followed in place", () => {
  const view = drawAt(
    OPENED,
    <Detaching>
      <a href={ACTIVITY}>
        <span>Words</span>
      </a>
    </Detaching>
  );
  try {
    const words = screen.getByText("Words");
    expect(pressOn(words), "the click was left to load the page").toBe(false);
    expect(
      words.isConnected,
      "the handler left the words in their link, so the case proves nothing"
    ).toBe(false);
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
  } finally {
    view.unmount();
  }
});

test("a plain click on a link's inner element that a handler detaches, in a link inside an editable text, is left to the editor", () => {
  const view = drawAt(
    OPENED,
    <Detaching>
      {/* biome-ignore lint/a11y/useSemanticElements: the case draws the attribute the editor's text carries. */}
      <div contentEditable role="textbox" suppressContentEditableWarning tabIndex={0}>
        <a href={ACTIVITY}>
          <span>Words</span>
        </a>
      </div>
    </Detaching>
  );
  try {
    const words = screen.getByText("Words");
    expect(pressOn(words), "a click on a link in an editable text was followed in place").toBe(
      true
    );
    expect(
      words.isConnected,
      "the handler left the words in their link, so the case proves nothing"
    ).toBe(false);
    expect(address()).toBe(OPENED);
  } finally {
    view.unmount();
  }
});

test("a plain click on a link in a part of an editable text drawn as not editable is followed in place", () => {
  const view = drawAt(
    OPENED,
    // biome-ignore lint/a11y/useSemanticElements: the case draws the attribute the editor's text carries.
    <div contentEditable role="textbox" suppressContentEditableWarning tabIndex={0}>
      <div contentEditable={false}>
        <a href={ACTIVITY}>Words</a>
      </div>
    </div>
  );
  try {
    expect(press("Words"), "the click was left to load the page").toBe(false);
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
  } finally {
    view.unmount();
  }
});

test("a plain click on a link's inner element that a handler detaches, in a part of an editable text drawn as not editable, is still followed in place", () => {
  const view = drawAt(
    OPENED,
    <Detaching>
      {/* biome-ignore lint/a11y/useSemanticElements: the case draws the attribute the editor's text carries. */}
      <div contentEditable role="textbox" suppressContentEditableWarning tabIndex={0}>
        <div contentEditable={false}>
          <a href={ACTIVITY}>
            <span>Words</span>
          </a>
        </div>
      </div>
    </Detaching>
  );
  try {
    const words = screen.getByText("Words");
    expect(pressOn(words), "the click was left to load the page").toBe(false);
    expect(
      words.isConnected,
      "the handler left the words in their link, so the case proves nothing"
    ).toBe(false);
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
  } finally {
    view.unmount();
  }
});

test("a link inside an editable text that stands in a part drawn as not editable is left to the editor", () => {
  const view = drawAt(
    OPENED,
    <div contentEditable={false}>
      {/* biome-ignore lint/a11y/useSemanticElements: the case draws the attribute the editor's text carries. */}
      <div contentEditable role="textbox" suppressContentEditableWarning tabIndex={0}>
        <a href={ACTIVITY}>Words</a>
      </div>
    </div>
  );
  try {
    expect(press("Words"), "a click on a link in an editable text was followed in place").toBe(
      true
    );
    expect(address()).toBe(OPENED);
  } finally {
    view.unmount();
  }
});

function TakenLink(): ReactNode {
  const navigate = useNavigate();
  return (
    <a
      href={ACTIVITY}
      onClick={(event) => {
        event.preventDefault();
        navigate("/issues/CORE-1/collaborators");
      }}
    >
      Taken
    </a>
  );
}

test("a click a link's own handler already took moves the router once, where that handler moved it", () => {
  const view = drawAt(OPENED, <TakenLink />);
  try {
    expect(press("Taken"), "the link's own handler left the click to load the page").toBe(false);
    expect(address(), "the rule moved the router after the link's own handler").toBe(
      "/issues/CORE-1/collaborators?issue_page=new"
    );
    act(() => held.navigate?.(-1));
    expect(address(), "the click moved the router twice").toBe(OPENED);
  } finally {
    view.unmount();
  }
});

function loadsDuring(run: () => void): string[] {
  const loads: string[] = [];
  const assign = spyOn(window.location, "assign").mockImplementation((url) => {
    loads.push(String(url));
  });
  const reload = spyOn(window.location, "reload").mockImplementation(() => {
    loads.push("reload");
  });
  try {
    run();
  } finally {
    assign.mockRestore();
    reload.mockRestore();
  }
  return loads;
}

function pressLoading(name: string): { readonly left: boolean; readonly loads: string[] } {
  let left = true;
  const loads = loadsDuring(() => {
    left = press(name);
  });
  return { left, loads };
}

const MODAL_DIALOGS: readonly {
  readonly box: { readonly "aria-modal"?: "true"; readonly role?: "dialog" };
  readonly what: string;
}[] = [
  { box: { "aria-modal": "true", role: "dialog" }, what: "a modal dialog" },
  { box: { role: "dialog" }, what: "a box with the dialog role alone" },
  { box: { "aria-modal": "true" }, what: "a box marked modal alone" },
];

for (const { box, what } of MODAL_DIALOGS) {
  test(`a plain click on a rendered link inside ${what} loads the issue's address with the parameter, and the router stays where it is`, () => {
    const view = drawAt(
      OPENED,
      <div {...box}>
        <a href={ACTIVITY}>Words</a>
      </div>
    );
    try {
      const { left, loads } = pressLoading("Words");
      expect(left, "the click was left to load the address without the parameter").toBe(false);
      expect(loads, "the click loaded no document").toEqual([`${ACTIVITY}?issue_page=new`]);
      expect(address(), "the router moved behind the dialog").toBe(OPENED);
    } finally {
      view.unmount();
    }
  });
}

function DetailsSheet({ children }: { children: ReactNode }): ReactNode {
  return (
    <aside aria-modal="true" role="dialog" {...{ [DETAILS_ATTRIBUTE]: "" }}>
      {children}
    </aside>
  );
}

test("a plain click on a rendered link in Details' own sheet is followed in place, and loads no document", () => {
  const view = drawAt(
    OPENED,
    <DetailsSheet>
      <a href={ACTIVITY}>Words</a>
    </DetailsSheet>
  );
  try {
    const { left, loads } = pressLoading("Words");
    expect(left, "the click was left to load the page").toBe(false);
    expect(loads, "the click in Details' own sheet loaded a document").toEqual([]);
    expect(address()).toBe(`${ACTIVITY}?issue_page=new`);
  } finally {
    view.unmount();
  }
});

test("a plain click on a rendered link in a modal dialog inside Details' own sheet loads the issue's address with the parameter", () => {
  const view = drawAt(
    OPENED,
    <DetailsSheet>
      <div aria-label="Reviews" aria-modal="true" role="dialog">
        <a href={ACTIVITY}>Words</a>
      </div>
    </DetailsSheet>
  );
  try {
    const { left, loads } = pressLoading("Words");
    expect(left, "the click was left to load the address without the parameter").toBe(false);
    expect(loads, "the click loaded no document").toEqual([`${ACTIVITY}?issue_page=new`]);
    expect(address(), "the router moved behind the dialog").toBe(OPENED);
  } finally {
    view.unmount();
  }
});

test("a plain click inside a modal dialog on a link that differs from the window's address only by its hash loads the document again", () => {
  window.history.replaceState(null, "", OPENED);
  const view = drawAt(
    OPENED,
    <div aria-modal="true" role="dialog">
      <a href="/issues/CORE-1#b-x">Words</a>
    </div>
  );
  try {
    const { left, loads } = pressLoading("Words");
    expect(left, "the click was left to load the address without the parameter").toBe(false);
    expect(loads, "the window was not asked to load the document again").toEqual([
      "/issues/CORE-1?issue_page=new#b-x",
      "reload",
    ]);
  } finally {
    view.unmount();
    window.history.replaceState(null, "", "/");
  }
});

for (const from of UNOPENED) {
  test(`from ${from}, a plain click on a rendered link to the issue is left to the browser`, () => {
    const view = drawAt(from, <a href={ACTIVITY}>Words</a>);
    try {
      expect(press("Words"), "the click was followed in place").toBe(true);
      expect(address()).toBe(from);
    } finally {
      view.unmount();
    }
  });
}

for (const away of ["/issues/CORE-2", "/inbox"]) {
  test(`once the reader moves to ${away}, a plain click on a rendered link to the first issue is left to the browser`, () => {
    const view = drawAt(OPENED, <a href={ACTIVITY}>Words</a>);
    try {
      move(away);
      expect(address()).toBe(away);
      expect(press("Words"), "the rule still followed the issue's links once the reader left").toBe(
        true
      );
      expect(address()).toBe(away);
    } finally {
      view.unmount();
    }
  });
}

function drawBothAt(path: string): RenderResult {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <KeepNewIssuePage>
        <KeepIssueParameter {...THREADS_TAB}>
          <Probe />
        </KeepIssueParameter>
      </KeepNewIssuePage>
    </MemoryRouter>
  );
}

test("?threads=1 is kept the same way: within the issue, by moves, links and plain clicks, and dropped on another issue", async () => {
  const view = drawBothAt("/issues/CORE-1/threads?threads=1");
  try {
    expect(activityHref()).toBe("/issues/CORE-1/activity?threads=1");
    move("/issues/CORE-1/comments/abc");
    expect(address()).toBe("/issues/CORE-1/comments/abc?threads=1");
    await userEvent.click(screen.getByRole("link", { name: "Activity" }));
    expect(address()).toBe("/issues/CORE-1/activity?threads=1");
    move("/issues/CORE-2/threads");
    expect(address()).toBe("/issues/CORE-2/threads");
  } finally {
    view.unmount();
  }
});

test("the two parameters are kept together, each where its own value is set", () => {
  const view = drawBothAt("/issues/CORE-1?issue_page=new&threads=1");
  try {
    move(ACTIVITY);
    expect(address()).toBe("/issues/CORE-1/activity?threads=1&issue_page=new");
    move("/issues/CORE-1/plan?threads=0");
    expect(address()).toBe("/issues/CORE-1/plan?threads=0&issue_page=new");
  } finally {
    view.unmount();
  }
});
