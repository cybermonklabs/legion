import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Agent } from "../../api/types";
import releaseCaptures from "./fixtures/tmux-3.8-release-captures.json";
import type { MachinePane, MachineWindow } from "./machine-model";
import { capturedLayout, capturedPanes } from "./tmux-capture-fixture";
import { type PaneCounts, WindowDrawing } from "./WindowDrawing";

const NOTHING_OWED: PaneCounts = { asksForYou: new Map(), unreadReplies: new Map() };

const THREE_PANES = "b05b,80x24,0,0[80x12,0,0,0,80x11,0,13{40x11,0,13,1,39x11,41,13,2}]";

const NOW = 1_762_000_000_000;

function session(sessionId: string, title: string, lastSeen = NOW - 30_000): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host: "sand-devbox",
    last_activity: null,
    last_seen: lastSeen,
    machine_id: "sand-devbox",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title,
  };
}

function pane(paneId: string, paneIndex: number, agent: Agent, extra?: Partial<MachinePane>) {
  return {
    otherSessions: [],
    paneId,
    paneIndex,
    session: agent,
    zoomed: false,
    ...extra,
  } satisfies MachinePane;
}

function window(panes: readonly MachinePane[], layout?: string): MachineWindow {
  return { layout, panes, windowId: "@1", windowIndex: 2, windowName: "agents" };
}

function draw(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{node}</QueryClientProvider>
    </MemoryRouter>
  );
}

function boxes(): HTMLElement[] {
  return screen.getAllByTestId("window-pane");
}

test("a window is drawn at its own aspect ratio, each pane at the layout's percentages", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = draw(
    <WindowDrawing
      counts={NOTHING_OWED}
      now={NOW}
      width={1440}
      window={window(
        [
          pane("%0", 0, session("a".repeat(16), "Planner")),
          pane("%1", 1, session("b".repeat(16), "Builder")),
        ],
        THREE_PANES
      )}
    />
  );
  try {
    expect(screen.getByTestId("window-drawing")).toHaveAttribute("data-drawn", "layout");
    const layout = screen.getByTestId("window-layout");
    expect(layout.style.height).toBe("864px");
    expect([layout.getAttribute("data-columns"), layout.getAttribute("data-rows")]).toEqual([
      "80",
      "24",
    ]);

    const [top, left, right] = boxes();
    expect(boxes().map((box) => box.getAttribute("data-pane"))).toEqual(["%0", "%1", "%2"]);
    expect([top.style.left, top.style.top, top.style.width, top.style.height]).toEqual([
      "0%",
      "0%",
      "100%",
      `${(12 / 24) * 100}%`,
    ]);
    expect([left.style.left, left.style.top, left.style.width, left.style.height]).toEqual([
      "0%",
      `${(13 / 24) * 100}%`,
      "50%",
      `${(11 / 24) * 100}%`,
    ]);
    expect([right.style.left, right.style.width]).toEqual([
      `${(41 / 80) * 100}%`,
      `${(39 / 80) * 100}%`,
    ]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a pane names its session and its state; one with no session says so and shows its index", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = draw(
    <WindowDrawing
      counts={NOTHING_OWED}
      now={NOW}
      width={1440}
      window={window(
        [
          pane("%0", 0, session("a".repeat(16), "Planner")),
          pane("%1", 1, session("b".repeat(16), "Builder", NOW - 30 * 60_000)),
        ],
        THREE_PANES
      )}
    />
  );
  try {
    const [top, left, right] = boxes();
    expect(top).toHaveAttribute("data-agent", "a".repeat(16));
    expect(within(top).getByText("Planner")).toBeDefined();
    expect(within(top).getByTestId("window-pane-state").textContent).toBe("Idle");
    expect(within(left).getByTestId("window-pane-state").textContent).toBe("Quiet");
    expect(right).not.toHaveAttribute("data-agent");
    expect(right.textContent).toBe("Pane 2No agent");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a pane with no session takes its index from the layout's order and the window's base", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = draw(
    <WindowDrawing
      counts={NOTHING_OWED}
      now={NOW}
      width={1440}
      window={window(
        [
          pane("%0", 1, session("a".repeat(16), "Planner")),
          pane("%1", 2, session("b".repeat(16), "Builder")),
        ],
        THREE_PANES
      )}
    />
  );
  try {
    expect(boxes().map((box) => box.getAttribute("data-pane-index"))).toEqual(["1", "2", "3"]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a zoomed pane is marked, and a pane two sessions name says how many", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = draw(
    <WindowDrawing
      counts={NOTHING_OWED}
      now={NOW}
      width={1440}
      window={window(
        [
          pane("%0", 0, session("a".repeat(16), "Planner"), { zoomed: true }),
          pane("%1", 1, session("b".repeat(16), "Builder"), {
            otherSessions: [session("c".repeat(16), "Stray")],
          }),
        ],
        THREE_PANES
      )}
    />
  );
  try {
    const [top, left] = boxes();
    expect(top).toHaveAttribute("data-zoomed", "true");
    expect(within(top).getByTestId("window-pane-zoomed").textContent).toBe("Zoomed");
    expect(left).toHaveAttribute("data-zoomed", "false");
    expect(within(left).getByTestId("window-pane-others").textContent).toBe(
      "1 other session names this pane"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a zoomed pane is marked in the complete saved JSON tiled layout", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const capture = releaseCaptures["zoomed-saved-tiled"];
  const panes = capturedPanes(capture).map(({ cell, paneIndex }, index) => {
    const reported = session(String(index).repeat(16), `Zoomed window pane ${paneIndex}`);
    return pane(cell.paneId, paneIndex, reported, { zoomed: capture.zoomed });
  });
  const view = draw(
    <WindowDrawing
      counts={NOTHING_OWED}
      now={NOW}
      width={1440}
      window={window(panes, capturedLayout(capture))}
    />
  );
  try {
    expect(screen.getByTestId("window-drawing").getAttribute("data-drawn")).toBe("layout");
    expect(screen.queryByTestId("window-pane-list")).toBeNull();
    const layout = screen.getByTestId("window-layout");
    expect([layout.getAttribute("data-columns"), layout.getAttribute("data-rows")]).toEqual([
      "200",
      "60",
    ]);
    const drawn = boxes();
    expect(drawn.map((box) => box.getAttribute("data-pane"))).toEqual(
      panes.map((reported) => reported.paneId)
    );
    const places = drawn.map(({ style }) => [style.left, style.top, style.width, style.height]);
    expect(places).toEqual([
      ["0%", "0%", "50%", "100%"],
      [`${(101 / 200) * 100}%`, "0%", `${(99 / 200) * 100}%`, "100%"],
    ]);
    expect(drawn.map((box) => box.getAttribute("data-zoomed"))).toEqual(["true", "true"]);
    for (const [index, reported] of panes.entries()) {
      expect(within(drawn[index]).getByTestId("window-pane-zoomed").textContent).toBe("Zoomed");
      const link = { name: reported.session.title };
      expect(within(drawn[index]).getAllByRole("link", link)).toHaveLength(1);
    }
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a pane box too narrow or too short to read draws the window as a list, and says why", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const panes = [pane("%0", 0, session("a".repeat(16), "Planner"))];
  const view = draw(
    <>
      {}
      <WindowDrawing
        counts={NOTHING_OWED}
        now={NOW}
        width={150}
        window={window(panes, THREE_PANES)}
      />
      {}
      <WindowDrawing
        counts={NOTHING_OWED}
        now={NOW}
        width={390}
        window={window(panes, "b000,80x50,0,0[80x1,0,0,0,80x48,0,2,1]")}
      />
    </>
  );
  try {
    expect(screen.queryByTestId("window-pane")).toBeNull();
    const [narrow, short] = screen.getAllByTestId("window-pane-list");
    for (const list of [narrow, short]) {
      expect(list).toHaveAttribute("data-reason", "panes-too-small");
      expect(within(list).getByTestId("window-pane-list-reason").textContent).toBe(
        "A pane of this window would be too small to read at this width, so its panes are listed in layout order instead."
      );
    }
    expect(
      within(narrow)
        .getAllByTestId("window-pane-row")
        .map((row) => row.getAttribute("data-pane"))
    ).toEqual(["%0", "%1", "%2"]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a window with no layout, and one whose layout will not read, are lists with their reasons", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const panes = [
    pane("%7", 7, session("a".repeat(16), "Planner")),
    pane("%4", 4, session("b".repeat(16), "Builder")),
  ];
  const view = draw(
    <>
      <WindowDrawing counts={NOTHING_OWED} now={NOW} width={1440} window={window(panes)} />
      <WindowDrawing
        counts={NOTHING_OWED}
        now={NOW}
        width={1440}
        window={window(panes, "b05b,80x24,0,0[80x12,0,0,0")}
      />
    </>
  );
  try {
    const [absent, refused] = screen.getAllByTestId("window-pane-list");
    expect(absent).toHaveAttribute("data-reason", "no-layout");
    expect(within(absent).getByTestId("window-pane-list-reason").textContent).toBe(
      "This window reported no layout, so its panes are listed by pane index instead."
    );
    expect(
      within(absent)
        .getAllByTestId("window-pane-row")
        .map((row) => row.getAttribute("data-pane"))
    ).toEqual(["%7", "%4"]);
    expect(refused).toHaveAttribute("data-reason", "unreadable-layout");
    expect(within(refused).getByTestId("window-pane-list-reason").textContent).toBe(
      "This window's layout could not be read, so its panes are listed by pane index instead."
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test.each(["positive-mixed", "negative-offset"] as const)(
  "a floating layout lists every reported session instead of drawing a tiled subset: %s",
  (arrangement) => {
    const agents = spyOn(api, "listAgents").mockResolvedValue([]);
    const capture = releaseCaptures[arrangement];
    const panes = capturedPanes(capture).map(({ cell, paneIndex }, index) => {
      const reported = session(String(index).repeat(16), `${arrangement} pane ${paneIndex}`);
      return pane(cell.paneId, paneIndex, reported);
    });
    panes.push(pane("%7", 3, session("d".repeat(16), "Just split")));
    const view = draw(
      <WindowDrawing
        counts={NOTHING_OWED}
        now={NOW}
        width={1440}
        window={window(panes, capturedLayout(capture))}
      />
    );
    try {
      const drawing = screen.getByTestId("window-drawing");
      expect(drawing.getAttribute("data-drawn")).toBe("list");
      expect(screen.queryByTestId("window-layout")).toBeNull();
      expect(screen.queryByTestId("window-pane")).toBeNull();
      const list = screen.getByTestId("window-pane-list");
      expect(list.getAttribute("data-reason")).toBe("unreadable-layout");
      const rows = within(list).getAllByTestId("window-pane-row");
      expect(rows.map((row) => row.getAttribute("data-pane"))).toEqual(
        panes.map((pane) => pane.paneId)
      );
      expect(rows.map((row) => row.getAttribute("data-pane-index"))).toEqual(
        panes.map((pane) => String(pane.paneIndex))
      );
      expect(rows.map((row) => row.getAttribute("data-agent"))).toEqual(
        panes.map((pane) => pane.session.session_id)
      );
      for (const [index, reported] of panes.entries()) {
        const link = { name: reported.session.title };
        expect(within(rows[index]).getAllByRole("link", link)).toHaveLength(1);
        expect(within(drawing).getAllByRole("link", link)).toHaveLength(1);
      }
      expect(screen.queryByTestId("window-unnamed-panes")).toBeNull();
    } finally {
      view.unmount();
      agents.mockRestore();
    }
  }
);

test("a pane whose session holds an open ask waiting on the viewer needs them", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = draw(
    <WindowDrawing
      counts={{ asksForYou: new Map([["a".repeat(16), 2]]), unreadReplies: new Map() }}
      now={NOW}
      width={1440}
      window={window(
        [
          pane("%0", 0, session("a".repeat(16), "Planner")),
          pane("%1", 1, session("b".repeat(16), "Builder")),
        ],
        THREE_PANES
      )}
    />
  );
  try {
    const [top, left] = boxes();

    expect(within(top).getByTestId("window-pane-state")).toHaveAttribute("data-state", "needs-you");
    expect(within(top).getByTestId("window-pane-state").textContent).toBe("Needs you");
    expect(within(left).getByTestId("window-pane-state")).toHaveAttribute("data-state", "idle");
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a pane whose session has replies the viewer has not read needs them too", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const view = draw(
    <WindowDrawing
      counts={{ asksForYou: new Map(), unreadReplies: new Map([["a".repeat(16), 1]]) }}
      now={NOW}
      width={1440}
      window={window(
        [pane("%0", 0, session("a".repeat(16), "Planner", NOW - 30 * 60_000))],
        THREE_PANES
      )}
    />
  );
  try {
    expect(within(boxes()[0]).getByTestId("window-pane-state")).toHaveAttribute(
      "data-state",
      "needs-you"
    );
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a pane the drawn layout does not name is named under the window, drawn or listed", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const split = session("c".repeat(16), "Just split");
  const panes = [
    pane("%0", 0, session("a".repeat(16), "Planner")),
    pane("%1", 1, session("b".repeat(16), "Builder")),
    pane("%2", 2, session("d".repeat(16), "Tester")),
    pane("%7", 3, split),
  ];
  const view = draw(
    <>
      {}
      <WindowDrawing
        counts={NOTHING_OWED}
        now={NOW}
        width={1440}
        window={window(panes, THREE_PANES)}
      />
      <WindowDrawing
        counts={NOTHING_OWED}
        now={NOW}
        width={150}
        window={window(panes, THREE_PANES)}
      />
      <WindowDrawing counts={NOTHING_OWED} now={NOW} width={1440} window={window(panes)} />
    </>
  );
  try {
    const blocks = screen.getAllByTestId("window-unnamed-panes");
    expect(blocks).toHaveLength(2);
    for (const block of blocks) {
      expect(within(block).getByTestId("window-unnamed-panes-reason").textContent).toBe(
        "This window holds a pane the layout it was drawn from does not name, so the session in that pane is named here rather than above. Each session reports the layout it last read, and a pane split off after that reading is in no cell of it."
      );
      const rows = within(block).getAllByTestId("window-unnamed-pane-row");
      expect(rows.map((row) => row.getAttribute("data-pane"))).toEqual(["%7"]);
      expect(rows[0]).toHaveAttribute("data-agent", split.session_id);
      expect(rows[0]).toHaveAttribute("data-pane-index", "3");
      expect(within(rows[0]).getByRole("link", { name: "Just split" })).toBeDefined();
    }
    expect(boxes().map((box) => box.getAttribute("data-pane"))).toEqual(["%0", "%1", "%2"]);
    const [tooSmall, noLayout] = screen.getAllByTestId("window-pane-list");
    expect(
      within(tooSmall)
        .getAllByTestId("window-pane-row")
        .map((row) => row.getAttribute("data-pane"))
    ).toEqual(["%0", "%1", "%2"]);
    expect(
      within(noLayout)
        .getAllByTestId("window-pane-row")
        .map((row) => row.getAttribute("data-pane"))
    ).toEqual(["%0", "%1", "%2", "%7"]);
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});

test("a session whose pane a fresher session took is named in that pane's box", () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const stray = session("c".repeat(16), "Stray");
  const moved = session("d".repeat(16), "Moved");
  const view = draw(
    <WindowDrawing
      counts={NOTHING_OWED}
      now={NOW}
      width={1440}
      window={window(
        [
          pane("%0", 0, session("a".repeat(16), "Planner")),
          pane("%1", 1, session("b".repeat(16), "Builder"), { otherSessions: [stray, moved] }),
        ],
        THREE_PANES
      )}
    />
  );
  try {
    const others = within(boxes()[1]).getByTestId("window-pane-others");
    expect(others.textContent).toBe("2 other sessions name this pane");
    expect(others).toHaveAttribute("title", "Other sessions naming this pane: Stray, Moved");
    expect(
      within(others)
        .getAllByTestId("window-pane-other")
        .map((mark) => mark.getAttribute("data-agent"))
    ).toEqual([stray.session_id, moved.session_id]);
    expect(within(boxes()[1]).queryByText("Stray")).toBeNull();
  } finally {
    view.unmount();
    agents.mockRestore();
  }
});
