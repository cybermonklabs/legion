import { expect, type Locator, type Page } from "@playwright/test";

import type { TmuxPlace } from "../web/src/api/types";
import { type FakeSession, setLiveSessions } from "./agents";

export interface Cell {
  readonly height: number;
  readonly paneId: string;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

export interface WindowSize {
  readonly columns: number;
  readonly rows: number;
}

export const THREE_PANE_SIZE: WindowSize = { columns: 80, rows: 24 };
export const THREE_PANE_LAYOUT =
  "b05b,80x24,0,0[80x12,0,0,0,80x11,0,13{40x11,0,13,1,39x11,41,13,2}]";
export const THREE_PANES: readonly Cell[] = [
  { height: 12, paneId: "%0", width: 80, x: 0, y: 0 },
  { height: 11, paneId: "%1", width: 40, x: 0, y: 13 },
  { height: 11, paneId: "%2", width: 39, x: 41, y: 13 },
];

export const FOUR_PANE_SIZE: WindowSize = { columns: 200, rows: 50 };
export const FOUR_PANE_LAYOUT =
  "b7c1,200x50,0,0[200x24,0,0{100x24,0,0,0,99x24,101,0,1},200x25,0,25{100x25,0,25,2,99x25,101,25,3}]";
export const FOUR_PANES: readonly Cell[] = [
  { height: 24, paneId: "%0", width: 100, x: 0, y: 0 },
  { height: 24, paneId: "%1", width: 99, x: 101, y: 0 },
  { height: 25, paneId: "%2", width: 100, x: 0, y: 25 },
  { height: 25, paneId: "%3", width: 99, x: 101, y: 25 },
];

export function onePaneLayout(paneNumber: number): string {
  return `b262,80x24,0,0,${paneNumber}`;
}

export const WIDE_SIZE: WindowSize = { columns: 203, rows: 64 };

const WIDE_ROW_PLAN = [
  { height: 15, panes: 6, y: 0 },
  { height: 15, panes: 6, y: 16 },
  { height: 15, panes: 6, y: 32 },
  { height: 16, panes: 4, y: 48 },
] as const;

function wideWindow(): { readonly cells: readonly Cell[]; readonly layout: string } {
  const cells: Cell[] = [];
  const rows: string[] = [];
  let paneNumber = 100;
  for (const row of WIDE_ROW_PLAN) {
    const width = (WIDE_SIZE.columns - (row.panes - 1)) / row.panes;
    const written: string[] = [];
    for (let index = 0; index < row.panes; index += 1) {
      const x = index * (width + 1);
      cells.push({ height: row.height, paneId: `%${paneNumber}`, width, x, y: row.y });
      written.push(`${width}x${row.height},${x},${row.y},${paneNumber}`);
      paneNumber += 1;
    }
    rows.push(`${WIDE_SIZE.columns}x${row.height},0,${row.y}{${written.join(",")}}`);
  }
  return {
    cells,
    layout: `9f2a,${WIDE_SIZE.columns}x${WIDE_SIZE.rows},0,0[${rows.join(",")}]`,
  };
}

export const WIDE = wideWindow();

export function machineSession(
  sessionId: string,
  title: string,
  options: { dir?: string; host: string; lastSeen: number; place?: TmuxPlace }
): FakeSession {
  return {
    capabilities: ["aside", "btw"],
    dir: options.dir ?? "/workspaces/legion",
    host: options.host,
    last_seen: options.lastSeen,
    machine_id: options.host,
    roles: [],
    session_id: sessionId,
    title,
    tmux_place: options.place,
  };
}

export async function openMachine(page: Page, host: string): Promise<void> {
  await page.goto(`/machines/${encodeURIComponent(host)}`);
  await expect(page.getByRole("heading", { level: 1, name: host })).toBeVisible();
}

export async function assertPaneProportions(
  drawing: Locator,
  cells: readonly Cell[],
  size: WindowSize
): Promise<void> {
  const layout = drawing.locator('[data-testid="window-layout"]');
  await expect(layout).toBeVisible();
  // The wait above drew the layout, and a drawn element has a box, so the box is there.
  const whole = await layout.boundingBox();
  if (whole === null) throw new Error("the drawing has no box");
  const boxes = drawing.locator('[data-testid="window-pane"]');
  expect(await boxes.evaluateAll((panes) => panes.map((pane) => pane.dataset.pane))).toEqual(
    cells.map((cell) => cell.paneId)
  );
  for (const cell of cells) {
    const pane = drawing.locator(`[data-testid="window-pane"][data-pane="${cell.paneId}"]`);
    await expect(pane).toBeVisible();
    // The wait above drew the pane, and a drawn element has a box, so the box is there.
    const box = await pane.boundingBox();
    if (box === null) throw new Error(`pane ${cell.paneId} has no box`);
    const widthShare = cell.width / size.columns;
    const heightShare = cell.height / size.rows;
    expect(box.width / whole.width, `pane ${cell.paneId} width share`).toBeGreaterThanOrEqual(
      widthShare * 0.99
    );
    expect(box.width / whole.width, `pane ${cell.paneId} width share`).toBeLessThanOrEqual(
      widthShare * 1.01
    );
    expect(box.height / whole.height, `pane ${cell.paneId} height share`).toBeGreaterThanOrEqual(
      heightShare * 0.99
    );
    expect(box.height / whole.height, `pane ${cell.paneId} height share`).toBeLessThanOrEqual(
      heightShare * 1.01
    );
  }
}

export const DRAW_HOST = "sand-devbox";
export const PERSON_SOCKET = "/tmp/tmux-1000/default";
export const DAEMON_SOCKET = "/var/run/legion/tmux-daemon.sock";

export const drawIds = {
  builder: "019a1c22-7e5c-7f9b-8a4a-5b2c6d9e0f22",
  builds: "019a1c25-ab8f-7c2e-9d7d-8e5f9a2b3c25",
  daemon: "019a1c26-bc9a-7d3f-ae8e-9f6a0b3c4d26",
  outside: "019a1c27-cdab-7e40-bf9f-0a7b1c4d5e27",
  planner: "019a1c21-6d4b-7e8a-bf39-4a1b5c8d9e21",
  stray: "019a1c24-9a7e-7b1d-8c6c-7d4e8f1a2b24",
  tester: "019a1c23-8f6d-7a0c-9b5b-6c3d7e0f1a23",
} as const;

export function tmuxPlace(overrides: Partial<TmuxPlace> = {}): TmuxPlace {
  return {
    layout: FOUR_PANE_LAYOUT,
    pane_id: "%0",
    pane_index: 0,
    server_pid: "4242",
    session_name: "main",
    socket: PERSON_SOCKET,
    window_id: "@1",
    window_index: 1,
    window_name: "agents",
    zoomed: false,
    ...overrides,
  };
}

export function drawnMachineSessions(now: number): FakeSession[] {
  return [
    machineSession(drawIds.planner, "Planner", {
      host: DRAW_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({ pane_id: "%0", pane_index: 0 }),
    }),
    machineSession(drawIds.builder, "Builder", {
      host: DRAW_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({ pane_id: "%1", pane_index: 1 }),
    }),
    machineSession(drawIds.tester, "Tester", {
      host: DRAW_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({ pane_id: "%2", pane_index: 2 }),
    }),
    machineSession(drawIds.stray, "Stray", {
      host: DRAW_HOST,
      lastSeen: now - 150_000,
      place: tmuxPlace({ pane_id: "%2", pane_index: 2 }),
    }),
    machineSession(drawIds.builds, "Builds", {
      host: DRAW_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({
        layout: onePaneLayout(4),
        pane_id: "%4",
        pane_index: 0,
        window_id: "@2",
        window_index: 2,
        window_name: "builds",
      }),
    }),
    machineSession(drawIds.daemon, "Legion daemon", {
      host: DRAW_HOST,
      lastSeen: now - 30_000,
      place: {
        layout: onePaneLayout(9),
        pane_id: "%9",
        pane_index: 0,
        server_pid: "9001",
        session_name: "legion",
        socket: DAEMON_SOCKET,
        window_id: "@7",
        window_index: 0,
        window_name: "daemon",
        zoomed: false,
      },
    }),
    machineSession(drawIds.outside, "Archivist", {
      host: DRAW_HOST,
      lastSeen: now - 30_000,
    }),
  ];
}

export async function seedDrawnMachine(now: number): Promise<void> {
  await setLiveSessions(drawnMachineSessions(now));
}

export const honestyIds = {
  drawn: "019a1c33-8f6d-7a0c-9b5b-6c3d7e0f1a33",
  elsewhere: "019a1c35-ab8f-7c2e-9d7d-8e5f9a2b3c35",
  here: "019a1c34-9a7e-7b1d-8c6c-7d4e8f1a2b34",
  kubeOne: "019a1c31-6d4b-7e8a-bf39-4a1b5c8d9e31",
  kubeTwo: "019a1c32-7e5c-7f9b-8a4a-5b2c6d9e0f32",
  reviewer: "019a1c36-bc9a-7d3f-ae8e-9f6a0b3c4d36",
};

export function lonePlace(paneNumber: number): TmuxPlace {
  return tmuxPlace({
    layout: onePaneLayout(paneNumber),
    pane_id: `%${paneNumber}`,
    server_pid: "7700",
    session_name: "work",
  });
}

export const WIDTH_HOST = "sand-laptop";

export const widthIds = {
  agentsFirst: "019a1c53-8f6d-7a0c-9b5b-6c3d7e0f1a53",
  agentsLast: "019a1c55-ab8f-7c2e-9d7d-8e5f9a2b3c55",
  agentsSixth: "019a1c54-9a7e-7b1d-8c6c-7d4e8f1a2b54",
  deploy: "019a1c52-7e5c-7f9b-8a4a-5b2c6d9e0f52",
  review: "019a1c56-bc9a-7d3f-ae8e-9f6a0b3c4d56",
  writerOne: "019a1c51-6d4b-7e8a-bf39-4a1b5c8d9e51",
  writerThree: "019a1c57-cdab-7e40-bf9f-0a7b1c4d5e57",
  writerTwo: "019a1c58-dbac-7f51-8a0a-1b8c2d5e6f58",
};

function widthPlace(overrides: Partial<TmuxPlace>): TmuxPlace {
  return tmuxPlace({
    layout: THREE_PANE_LAYOUT,
    server_pid: "5150",
    session_name: "work",
    window_name: "release-notes",
    ...overrides,
  });
}

export function widthMachineSessions(now: number): FakeSession[] {
  const lastSeen = now - 30_000;
  return [
    machineSession(widthIds.writerOne, "Release writer", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({ pane_id: "%0", pane_index: 0 }),
    }),
    machineSession(widthIds.writerTwo, "Release reviewer", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({ pane_id: "%1", pane_index: 1 }),
    }),
    machineSession(widthIds.writerThree, "Release tester", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({ pane_id: "%2", pane_index: 2 }),
    }),
    machineSession(widthIds.deploy, "Deploy watcher", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({
        layout: onePaneLayout(20),
        pane_id: "%20",
        pane_index: 0,
        window_id: "@2",
        window_index: 2,
        window_name: "deploy-watch",
      }),
    }),
    machineSession(widthIds.agentsFirst, "Agent one", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({
        layout: WIDE.layout,
        pane_id: "%100",
        pane_index: 0,
        window_id: "@3",
        window_index: 3,
        window_name: "agents",
      }),
    }),
    machineSession(widthIds.agentsSixth, "Agent six", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({
        layout: WIDE.layout,
        pane_id: "%105",
        pane_index: 5,
        window_id: "@3",
        window_index: 3,
        window_name: "agents",
      }),
    }),
    machineSession(widthIds.agentsLast, "Agent twenty-two", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({
        layout: WIDE.layout,
        pane_id: "%121",
        pane_index: 21,
        window_id: "@3",
        window_index: 3,
        window_name: "agents",
      }),
    }),
    machineSession(widthIds.review, "Layout reviewer", {
      host: WIDTH_HOST,
      lastSeen,
      place: widthPlace({
        layout: onePaneLayout(30),
        pane_id: "%30",
        pane_index: 0,
        window_id: "@4",
        window_index: 4,
        window_name: "layout-review",
      }),
    }),
  ];
}

export async function seedWidthMachine(now: number): Promise<void> {
  await setLiveSessions(widthMachineSessions(now));
}

export async function stripScrolls(page: Page): Promise<boolean> {
  return await page
    .locator('[data-testid="window-strip"]')
    .evaluate((strip) => strip.scrollWidth > strip.clientWidth + 0.5);
}

export async function stripIsOneRow(page: Page): Promise<boolean> {
  return await page
    .locator('[data-testid="window-pick"]')
    .evaluateAll((picks) =>
      picks.every(
        (pick) =>
          Math.abs(pick.getBoundingClientRect().top - picks[0].getBoundingClientRect().top) < 1
      )
    );
}

export async function stripPicksInside(page: Page): Promise<boolean> {
  return await page.locator('[data-testid="window-strip"]').evaluate((strip) => {
    const box = strip.getBoundingClientRect();
    const picks = [...strip.querySelectorAll('[data-testid="window-pick"]')];
    return (
      picks.length > 0 &&
      picks.every((pick) => {
        const edge = pick.getBoundingClientRect();
        return edge.left >= box.left - 0.5 && edge.right <= box.right + 0.5;
      })
    );
  });
}
