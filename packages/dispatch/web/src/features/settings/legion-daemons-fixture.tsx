/**
 * What `LegionDaemonsSection.test.tsx` and `LegionDaemonsSection.held.test.tsx` both draw the
 * Settings page's Legion section with: the daemon routes' server state, the section rendered
 * against it, and that server with its writes and reads held.
 */
import { afterEach, beforeAll, spyOn } from "bun:test";
import type { LegionAdmissionBlocksResponse } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";

import { api } from "../../api/client";
import type { AuthenticatedUser, LegionSetting } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { LegionDaemonsSection } from "./LegionDaemonsSection";

/** Every spy a test installed, put back when it ends, so one test's identity or answers are
 *  never the next one's. */
export const spies: { mockRestore(): void }[] = [];

/** Registers what each file of these rows needs: call once at module scope. The rows draw through
 *  the shared renderer, whose Markdown engine loads lazily, and they run in random order, so the
 *  file loads the engine before its first row, whichever row that is; and each row ends with its
 *  section unmounted and its spies put back (`spies`). */
export function installSectionRig() {
  beforeAll(async () => {
    await warmMarkdownRenderer();
  });

  afterEach(() => {
    cleanup();
    for (const spy of spies.splice(0)) spy.mockRestore();
  });
}

export const setting: LegionSetting = {
  created_by: { id: "alice", kind: "user" },
  project: "ACME",
  state_url: "http://127.0.0.1:9731",
  updated_at: "2026-11-03T05:04:00Z",
};

/** CORE's daemon, at an address of its own. */
export const coreSetting: LegionSetting = {
  ...setting,
  project: "CORE",
  state_url: "https://daemon.example",
};

/** The four calls the section makes, over rows a test holds. */
export interface LegionServer {
  get(project: string): Promise<LegionSetting | null>;
  blocks(): Promise<LegionAdmissionBlocksResponse>;
  put(project: string, stateUrl: string): Promise<LegionSetting>;
  remove(project: string): Promise<void>;
}

/** The Legion daemon routes' server state as the Settings page reaches it: at most one row per
 *  project, read one project at a time, `null` for a project that names none and for one whose
 *  address its daemon's first good snapshot answer retired (`retired`), as the route answers both;
 *  and every project Dispatch reads a daemon of, read across projects (`blocks`): each with a row,
 *  retired or not, and each recorded from its daemon's snapshot with none (`bus`). A save of a
 *  project moves its URL and types it again, and a removal forgets the project's daemon whichever
 *  it had, so the read a write settles into answers what the write did rather than the fixture it
 *  started from. */
export function legionServer(
  initial: readonly LegionSetting[],
  retired: readonly string[] = [],
  bus: readonly string[] = []
): LegionServer {
  let rows = initial.map((row) => ({ ...row }));
  const retiredProjects = new Set(retired);
  const busProjects = new Set(bus);
  return {
    get: async (project: string): Promise<LegionSetting | null> => {
      const row = rows.find((one) => one.project === project);
      return row === undefined || retiredProjects.has(project) ? null : { ...row };
    },
    blocks: async (): Promise<LegionAdmissionBlocksResponse> => ({
      projects: [...new Set([...rows.map((row) => row.project), ...busProjects])]
        .sort()
        .map((project) => ({ admission: null, observed_at: null, project })),
    }),
    put: async (project: string, stateUrl: string): Promise<LegionSetting> => {
      const saved: LegionSetting = {
        ...setting,
        project,
        state_url: stateUrl,
        updated_at: "2026-11-04T06:00:00Z",
      };
      rows = [...rows.filter((row) => row.project !== project), saved];
      retiredProjects.delete(project);
      return { ...saved };
    },
    remove: async (project: string): Promise<void> => {
      rows = rows.filter((row) => row.project !== project);
      retiredProjects.delete(project);
      busProjects.delete(project);
    },
  };
}

/** Renders the section against `server`, over a deployment of two projects, ACME and CORE, in
 *  `queryClient`, which a case that stops a late write reaches as the shell's indicator does.
 *  `human` is what `/auth/whoami` says: a person is offered the field and the Remove, a bearer is
 *  not. A bearer's answer names a kind the browser's own contract does not — the SPA types the
 *  route by the one answer it is meant to get — so this writes the answer a bearer really
 *  receives. */
export async function renderSection(
  server: LegionServer,
  human = true,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue(
    human
      ? { event_head: "0", kind: "user", login: "alice" }
      : ({ event_head: "0", kind: "agent", login: "alice" } as unknown as AuthenticatedUser)
  );
  const getLegionDaemon = spyOn(api, "getLegionDaemon").mockImplementation(server.get);
  const getLegionAdmissionBlocks = spyOn(api, "getLegionAdmissionBlocks").mockImplementation(
    server.blocks
  );
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(
    ["ACME", "CORE"].map((key) => ({
      created_at: "2026-09-01T00:00:00Z",
      gated_steps: [],
      key,
      name: key,
      open_asks: 0,
      proven_sessions: false,
    }))
  );
  spies.push(whoAmI, getLegionDaemon, getLegionAdmissionBlocks, listProjects);
  spies.push({ mockRestore: () => queryClient.clear() });
  render(
    <QueryClientProvider client={queryClient}>
      <LegionDaemonsSection />
    </QueryClientProvider>
  );
  return within(await screen.findByRole("region", { name: "Legion" }));
}

/** `server` with every read it is asked recorded by project, in order, and every write held
 *  until the row answers it (`answer`): the write reaches the server's rows only then, or, with
 *  `savedFirst`, at once, its answer alone held. Once `holdReads` is called, each read answers
 *  what the server held when it was asked, but only as the row lets it go - the oldest first
 *  (`releaseRead`), or all (`releaseReads`, which also ends the holding) - as a read Dispatch took
 *  before a write and answers after it does. */
export function heldWrites(
  server: LegionServer,
  { savedFirst = false }: { readonly savedFirst?: boolean } = {}
): {
  answer: () => void;
  holdReads: () => void;
  reads: string[];
  releaseRead: () => void;
  releaseReads: () => void;
  server: LegionServer;
} {
  const reads: string[] = [];
  const answer = Promise.withResolvers<void>();
  const heldReads: (() => void)[] = [];
  let holding = false;
  return {
    answer: () => answer.resolve(),
    holdReads: () => {
      holding = true;
    },
    reads,
    releaseRead: () => heldReads.shift()?.(),
    releaseReads: () => {
      holding = false;
      for (const release of heldReads.splice(0)) release();
    },
    server: {
      blocks: server.blocks,
      get: async (project) => {
        reads.push(project);
        // The server's answer as the read reaches it, before the row lets it go.
        const row = await server.get(project);
        if (holding) {
          const released = Promise.withResolvers<void>();
          heldReads.push(released.resolve);
          await released.promise;
        }
        return row;
      },
      put: async (project, stateUrl) => {
        if (savedFirst) {
          const saved = await server.put(project, stateUrl);
          await answer.promise;
          return saved;
        }
        await answer.promise;
        return server.put(project, stateUrl);
      },
      remove: async (project) => {
        if (savedFirst) {
          await server.remove(project);
          await answer.promise;
          return;
        }
        await answer.promise;
        return server.remove(project);
      },
    },
  };
}

/** Each daemon state URL the section lists, top to bottom. */
export function shownUrls(): (string | null)[] {
  return Array.from(
    document.querySelectorAll("[data-legion-daemon-url]"),
    (cell) => cell.textContent
  );
}
