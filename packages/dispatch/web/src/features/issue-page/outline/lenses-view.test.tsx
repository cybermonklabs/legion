import { afterEach, describe, expect, jest, test } from "bun:test";
import type { ConstraintRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, type WriteBounds, type WriteRequest } from "../../../api/client";
import { ConstrainedBy, ConstraintList } from "../lenses-view/Constraints";
import { LensControl, type LensControlProps } from "../lenses-view/LensControl";
import { LensList, type LensListProps } from "../lenses-view/LensList";
import type { LensTextRenderer } from "../lenses-view/LensRow";
import { canonicalNodeAddress } from "../lenses-view/canonical-lenses";
import {
  createLensApi,
  createLensTransport,
  type LensApi,
  type LensInvocationInput,
  type LensInvoked,
  type LensKindsRead,
  type LensRead,
  type LensTransport,
  lensQueryKeys,
  type NodeLenses,
  nodeLensesQuery,
} from "../lenses-view/lens-api";
import {
  drawsLenses,
  type LensInvokeState,
  type LensLanding,
  lensCatalogueState,
  lensControlEligible,
  lensGraphHref,
  lensInvokeReducer,
  lensLanding,
  lensNodeId,
  lensReference,
  projectLensChain,
  projectLensList,
} from "../lenses-view/lens-model";
import { LENS_WORDS } from "../page-words";
import { MemoSurface } from "./MemoSurface";
import { lensEligibility } from "./node-kind-tables";
import type { OutlineHost } from "./outline-source";

const KEY = "CORE-1";
const ON = `dispatch://${KEY}/comment/comment-one`;
const MEMO = `dispatch://${KEY}/spec#b-memo`;
const TIME = "2026-12-10T12:00:00Z";
const KIND = {
  id: "pre-mortem",
  ref: "dispatch://lens_kind/pre-mortem",
  words: "Pre-mortem with the whole long catalogue name kept without a cut",
  sources: [
    {
      id: "source-one",
      ref: "dispatch://constraint/source-one",
      standard: "The source's whole name",
      reference: "https://example.com/source",
    },
  ],
};
const CATALOGUE: LensKindsRead = { items: [KIND], total: 1, limit: 1, offset: 0 };
const clients: QueryClient[] = [];
const plain: LensTextRenderer = (text) => <p>{text}</p>;

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) client.clear();
});

function lens(index: number, fields: Partial<LensRead> = {}): LensRead {
  return {
    address: `dispatch://lens/lens-${index}`,
    kind: KIND,
    on: ON,
    author: { id: "alice", kind: "person" },
    created_at: TIME,
    verdict: `Verdict ${index}`,
    state: "live",
    visibility: "project",
    triggered_by: [],
    triggered: [],
    findings: [],
    risks: [],
    ...fields,
  };
}

function nodeRead(lenses: LensRead[] = [], address = ON): NodeLenses {
  return {
    on: { address, kind: "comment", state: "live", visibility: "project" },
    lens: null,
    lenses,
    chains: [],
  };
}

function invoked(read: LensRead): LensInvoked {
  return {
    address: read.address,
    id: lensNodeId(read.address),
    kind: KIND.id,
    on: read.on ?? ON,
    author: read.author,
    created_at: read.created_at,
    verdict: read.verdict,
    state: read.state,
    visibility: read.visibility,
    triggered_by: read.triggered_by?.[0] ?? null,
    findings: [],
  };
}

function resource(initial: LensRead[] = [], address = ON) {
  const state = { read: nodeRead(initial, address) };
  const api = {
    listLensKinds: jest.fn(async () => CATALOGUE),
    getNodeLenses: jest.fn(async () => state.read),
    getLensChain: jest.fn(async () => state.read),
    invokeLens: jest.fn(
      async (
        issueKey: string,
        input: LensInvocationInput,
        bounds: WriteBounds
      ): Promise<LensInvoked> => {
        expect(issueKey).not.toBe("");
        expect(bounds.key).not.toBe("");
        const made = lens((state.read.lenses?.length ?? 0) + 100, { on: input.on });
        state.read = { ...state.read, lenses: [...(state.read.lenses ?? []), made] };
        return invoked(made);
      }
    ),
  } satisfies LensApi;
  return { api, state };
}

function draw(children: ReactNode, server = resource()) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  clients.push(client);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(lensQueryKeys.on(server.state.read.on.address), server.state.read);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
  return { client, view, user: userEvent.setup() };
}

function list(read: NodeLenses, props: Partial<LensListProps> = {}) {
  return (
    <div aria-label="Issue" role="tree">
      <LensList issueKey={KEY} nodeDrawn read={read} renderText={plain} view="graph" {...props} />
    </div>
  );
}

function InvokeHost({
  api,
  address = ON,
  view = "conversation",
  placement = "row",
  onLanded,
}: {
  readonly api: LensApi;
  readonly address?: string;
  readonly view?: OutlineHost;
  readonly placement?: LensControlProps["placement"];
  readonly onLanded?: (landing: LensLanding) => void;
}): ReactNode {
  const [focus, setFocus] = useState<string>();
  // The host's first read is supplied by the page, not a first-paint lens request.
  const read = useQuery({ ...nodeLensesQuery(address, api), enabled: false }).data;
  const lenses =
    read === undefined ? null : (
      <LensList
        api={api}
        focusLensId={focus}
        issueKey={KEY}
        nodeDrawn
        placement={placement}
        read={read}
        renderText={plain}
        view={view}
      />
    );
  const control = (
    <LensControl
      api={api}
      issueKey={KEY}
      onLanded={(landing) => {
        onLanded?.(landing);
        if (landing.kind === "focus") setFocus(landing.id);
      }}
      placement={placement}
      target={{ address, kind: placement === "memo" ? "memo" : "comment" }}
      view={view}
    />
  );
  return placement === "memo" ? (
    <MemoSurface focusedActs={control} nodeId="memo">
      <p>The memo keeps its three whole sentences. The second sentence. The third sentence.</p>
      {lenses}
    </MemoSurface>
  ) : (
    <div aria-label="Issue" role="tree">
      <div aria-level={1} data-node-id="comment-one" data-node-row="" role="treeitem" tabIndex={0}>
        The comment's words.
        {control}
      </div>
      {lenses}
    </div>
  );
}

function required<T>(value: T | null | undefined): T {
  if (value == null) throw new Error("The test's required node is absent.");
  return value;
}

async function pickFirst(user: UserEvent) {
  await user.click(screen.getByRole("button", { name: /^Lens$/ }));
  await user.click(await screen.findByRole("menuitem"));
}

describe("Task 23's exact v2 lens boundary", () => {
  test("canonical targets keep supported store addresses and complete finding identities", () => {
    expect(canonicalNodeAddress({ id: "comment-one", kind: "comment" })).toBe(
      "comment/comment-one"
    );
    expect(canonicalNodeAddress({ id: `${KEY}/spec#r1`, kind: "block" })).toBe(`${KEY}/spec#r1`);
    expect(canonicalNodeAddress({ id: "lens-one", kind: "lens" })).toBe(
      "dispatch://lens/lens-one"
    );
    expect(lensNodeId("lens/lens-one#finding-one")).toBe("lens/lens-one#finding-one");
    expect(lensNodeId("dispatch://lens/lens-one#b-finding-one")).toBe(
      "lens/lens-one#finding-one"
    );
  });

  test("uses the catalogue, node, chain-only selector and the existing keyed writer", async () => {
    const reads: string[] = [];
    const writes: WriteRequest[] = [];
    const bounds: WriteBounds = { key: "same-store-key", login: "alice" };
    const transport: LensTransport = {
      async read<T>(path: string): Promise<T> {
        reads.push(path);
        return {} as T;
      },
      async write<T>(request: WriteRequest<T>, given: WriteBounds): Promise<T> {
        expect(given).toBe(bounds);
        writes.push(request);
        return {} as T;
      },
    };
    const api = createLensApi(transport);
    await api.listLensKinds();
    await api.getNodeLenses(ON);
    await api.getLensChain("dispatch://lens/one");
    await api.invokeLens("OTHER-2", { on: ON, kind: KIND.id }, bounds);
    expect(reads).toEqual([
      "/api/v2/lens-kinds",
      `/api/v2/lenses?${new URLSearchParams({ on: ON })}`,
      `/api/v2/lenses?${new URLSearchParams({ chain: "dispatch://lens/one" })}`,
    ]);
    expect(writes).toEqual([
      {
        method: "POST",
        path: "/api/v2/issues/OTHER-2/lenses",
        body: { on: ON, kind: KIND.id },
      },
    ]);
    expect(lensQueryKeys.kinds()).toEqual(["lens-kinds"]);
    expect(lensQueryKeys.on(ON)).toEqual(["lenses", "on", ON]);
    expect(lensQueryKeys.chain("dispatch://lens/one")).toEqual([
      "lenses",
      "chain",
      "dispatch://lens/one",
    ]);
  });

  test("preserves the page envelope and the server's refusal code and words", async () => {
    const fetcher = jest.fn(async () => Response.json(CATALOGUE));
    const transport = createLensTransport(fetcher);
    expect(await transport.read<LensKindsRead>("/api/v2/lens-kinds")).toEqual(CATALOGUE);
    const refusal = createLensTransport(async () =>
      Response.json({ code: "NODE_GONE", error: "The target was removed." }, { status: 409 })
    );
    await expect(refusal.read("/api/v2/lenses")).rejects.toMatchObject({
      code: "NODE_GONE",
      message: "The target was removed.",
      status: 409,
    });
  });
});

describe("lenses from their node's read", () => {
  test("LI-01/02: preserves invocation order and never supplies a missing parent", () => {
    const read = nodeRead([lens(9), lens(2)]);
    for (const view of ["conversation", "graph", "documents"] as const) {
      const model = projectLensList({ issueKey: KEY, read, nodeDrawn: true, view });
      expect(model.lenses.map((item) => item.id)).toEqual(["lens-9", "lens-2"]);
      expect(projectLensList({ issueKey: KEY, read, nodeDrawn: false, view }).lenses).toEqual([]);
    }
    const { view } = draw(list(read));
    expect(
      [...view.container.querySelectorAll("[data-node-row]")].map((row) =>
        row.getAttribute("data-node-id")
      )
    ).toEqual(["lens-9", "lens-2"]);
    for (const row of view.container.querySelectorAll("[data-node-row]")) {
      expect(row).toHaveAttribute("aria-level", "2");
    }
  });

  test("LI-03/04: whole kind, verdict, author, time and all recorded findings", () => {
    const read = nodeRead([
      lens(1, {
        findings: [
          {
            address: "dispatch://lens/lens-1#b-finding-one",
            text: "The whole finding, with no source cut.",
            rank: 31,
            state: "proposed",
            visibility: "author",
          },
        ],
      }),
      lens(2, { verdict: null }),
    ]);
    const { view } = draw(list(read));
    const first = required(view.container.querySelector<HTMLElement>('[data-node-id="lens-1"]'));
    expect(first.querySelector("[data-lens-kind-words]")).toHaveTextContent(KIND.words);
    expect(first).toHaveTextContent("Verdict 1");
    expect(first.querySelector("[data-node-author]")).toHaveTextContent("alice");
    expect(first.querySelector("time")).toHaveAttribute("datetime", TIME);
    expect(view.container.querySelector('[data-node-id="lens-2"]')).toHaveTextContent(
      "No verdict yet"
    );
    const finding = required(
      view.container.querySelector('[data-node-id="lens/lens-1#finding-one"]')
    );
    expect(finding).toHaveAttribute("aria-level", "3");
    expect(finding.querySelector("[data-node-words]")).toHaveTextContent(
      "The whole finding, with no source cut."
    );
    expect(finding).toHaveTextContent("Proposed");
    expect(finding).toHaveTextContent("Only you");
  });

  test("LI-05: risks keep warning, prevention and actual checks or Prevented by nothing", () => {
    const check = `dispatch://${KEY}/spec#b-c-one`;
    const risks = [true, false].map((covered, index) => ({
      address: `dispatch://risk/risk-${index}`,
      heading: `Risk ${index}'s whole heading`,
      early_warning: "The early warning's whole words.",
      prevention: "The prevention's whole words.",
      prevented_by: covered ? [check] : [],
      state: "live" as const,
      visibility: "project" as const,
    }));
    const { view } = draw(
      list(nodeRead([lens(1, { risks })]), {
        name: (address) => (address === check ? "c-one: the whole prevention check" : undefined),
      })
    );
    for (const risk of risks) {
      const row = required(
        view.container.querySelector<HTMLElement>(`[data-node-id="${lensNodeId(risk.address)}"]`)
      );
      expect(row).toHaveAttribute("aria-level", "3");
      expect(row).toHaveTextContent(risk.heading);
      expect(row).toHaveTextContent(risk.early_warning);
      expect(row).toHaveTextContent(risk.prevention);
    }
    const covered = required(view.container.querySelector<HTMLElement>('[data-node-id="risk-0"]'));
    expect(within(covered).getByRole("link")).toHaveTextContent(
      "c-one: the whole prevention check"
    );
    expect(covered).not.toHaveTextContent("Prevented by nothing");
    expect(view.container.querySelector('[data-node-id="risk-1"]')).toHaveTextContent(
      "Prevented by nothing"
    );
  });

  test("LI-06: a cut exposes the whole chain, one read including all sixty identities and triggers", async () => {
    const all = Array.from({ length: 60 }, (_, index) =>
      lens(index, {
        triggered_by: index === 0 ? [] : [`dispatch://lens/lens-${index - 1}`],
        triggered: index === 59 ? [] : [`dispatch://lens/lens-${index + 1}`],
      })
    );
    const server = resource([required(all[0])]);
    server.state.read.chains = [
      { lenses: all.slice(0, 50), stopped_at: required(all[50]).address },
    ];
    const whole: NodeLenses = {
      ...nodeRead(),
      lens: required(all[0]),
      chains: [{ lenses: all, stopped_at: null }],
    };
    const held = Promise.withResolvers<NodeLenses>();
    server.api.getLensChain.mockImplementation(() => held.promise);
    const { view, user } = draw(list(server.state.read, { api: server.api }), server);
    expect(server.api.getLensChain).not.toHaveBeenCalled();
    expect(view.container).toHaveTextContent("More lenses past this one");
    await user.click(screen.getByRole("button", { name: /the whole chain/i }));
    expect(screen.getByRole("status")).toHaveTextContent("Loading the whole chain");
    await act(async () => held.resolve(whole));
    const panel = required(view.container.querySelector<HTMLElement>("[data-lens-chain-view]"));
    await waitFor(() => expect(panel.querySelectorAll("[data-lens-id]")).toHaveLength(60));
    expect(projectLensChain(whole, KEY).map((item) => item.id)).toEqual(
      all.map((item) => lensNodeId(item.address))
    );
    for (const item of all) {
      const row = required(
        panel.querySelector<HTMLElement>(`[data-lens-id="${lensNodeId(item.address)}"]`)
      );
      expect(
        [...row.querySelectorAll<HTMLElement>("button[data-lens-trigger-address]")].map(
          (button) => button.dataset.lensTriggerAddress
        )
      ).toEqual([...(item.triggered_by ?? []), ...(item.triggered ?? [])]);
      if ((item.triggered_by?.length ?? 0) > 0) expect(row).toHaveTextContent("Triggered by");
      if ((item.triggered?.length ?? 0) > 0) expect(row).toHaveTextContent("Triggered");
    }
    await user.click(within(panel).getByRole("button", { name: /^Close$/ }));
    await user.click(screen.getByRole("button", { name: /the whole chain/i }));
    expect(server.api.getLensChain).toHaveBeenCalledTimes(1);
  });

  test("LI-06: chain failure, Retry and gone are not an empty whole chain", async () => {
    const server = resource([lens(1)]);
    server.state.read.chains = [{ lenses: [lens(1), lens(2)], stopped_at: null }];
    server.api.getLensChain.mockRejectedValueOnce(new ApiError(404, { error: "Gone" }));
    const { user } = draw(list(server.state.read, { api: server.api }), server);
    await user.click(screen.getByRole("button", { name: /the whole chain/i }));
    expect(await screen.findByRole("alert")).toHaveTextContent("no longer available");
    await user.click(screen.getByRole("button", { name: /^Retry$/ }));
    await waitFor(() => expect(server.api.getLensChain).toHaveBeenCalledTimes(2));
  });

  test("LI-07/08: margins keep their lenses; Spec alone also draws lenses on visible rows", () => {
    const read = nodeRead([lens(1)]);
    for (const view of ["spec", "verification", "decisions", "plan"] as const) {
      expect(drawsLenses(view, "row", true)).toBe(view === "spec");
      expect(drawsLenses(view, "memo", true)).toBe(false);
      expect(drawsLenses(view, "margin", true)).toBe(true);
    }
    const { view } = draw(list(read, { view: "spec", placement: "margin" }));
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    expect(view.container.querySelector("[data-margin-lens]")).toHaveTextContent(KIND.words);
  });
});

describe("constraints and reference words", () => {
  const constraint: ConstraintRead = {
    id: "constraint-one",
    address: "dispatch://constraint/constraint-one",
    standard: "The complete external standard",
    reference: "https://example.com/standard",
    measurement: null,
    value: null,
    taken_where: null,
    author: { id: "alice", kind: "person" },
    created_at: TIME,
    state: "live",
    visibility: "project",
  };

  test("LI-09/10: top-level Graph constraint, source, author/time, bound and catalogue chips", async () => {
    const opened = jest.fn();
    const chip = { address: constraint.address, words: constraint.standard ?? "Constraint" };
    const { view, user } = draw(
      <>
        <div aria-label="Issue" role="tree">
          <ConstraintList
            constraints={[constraint]}
            controls={{ issueKey: KEY }}
            renderText={plain}
            view="graph"
          />
        </div>
        <ConstrainedBy
          constraints={[chip, { ...chip, address: "catalogue", catalogue: true }]}
          onOpenNode={opened}
          view="spec"
        />
      </>
    );
    const row = required(
      view.container.querySelector<HTMLElement>('[data-node-id="constraint-one"]')
    );
    expect(row).toHaveAttribute("aria-level", "1");
    expect(row).toHaveTextContent(constraint.standard ?? "");
    expect(row).toHaveTextContent(constraint.reference ?? "");
    expect(row.querySelector("[data-node-author]")).toHaveTextContent("alice");
    expect(row.querySelector("time")).toHaveAttribute("datetime", TIME);
    expect(view.container).toHaveTextContent("Constrained by");
    await user.click(screen.getByRole("button", { name: constraint.standard ?? "" }));
    expect(opened).toHaveBeenCalledWith(constraint.address);
    expect(
      screen.getAllByText(constraint.standard ?? "").some((node) => node.tagName === "SPAN")
    ).toBe(true);
  });

  test("LI-18: labels and reference chips expose no storage kind or edge token", () => {
    const labels = ["lens", "lens_block", "lens_kind", "risk", "constraint"].map(
      (kind) => lensReference(KEY, `dispatch://${kind}/one`).words
    );
    const text = `${Object.values(LENS_WORDS).join(" ")} ${labels.join(" ")}`;
    expect(text).not.toMatch(
      /\b(lens_block|lens_kind|triggered_by|constrained_by|prevented_by|has_kind)\b/
    );
    expect(labels).toEqual(["Lens", "Finding", "Lens kind", "Risk", "Constraint"]);
  });
});

describe("the catalogue and invocation state machine", () => {
  test("LI-11: eligibility comes only from the shared kind table", () => {
    for (const [kind, eligible] of Object.entries(lensEligibility)) {
      expect(lensControlEligible({ address: ON, kind })).toBe(eligible);
    }
    expect(lensControlEligible({ address: ON, kind: "unknown" })).toBe(false);
    const { view } = draw(
      <LensControl issueKey={KEY} target={{ address: ON, kind: "person" }} view="graph" />
    );
    expect(view.container.querySelector("button")).toBeNull();
  });

  test("lens-catalogue/* and lens-invoke/* remain distinct and ignore repeated picks", () => {
    expect(lensCatalogueState(undefined, null, true).phase).toBe("lens-catalogue/loading");
    expect(lensCatalogueState(undefined, new Error("Failed"), false).phase).toBe(
      "lens-catalogue/failed"
    );
    expect(lensCatalogueState([], null, false).phase).toBe("lens-catalogue/ready");
    const initial: LensInvokeState = { phase: "lens-invoke/idle" };
    const pending = lensInvokeReducer(initial, { type: "pick", kind: KIND });
    expect(pending.phase).toBe("lens-invoke/pending");
    expect(lensInvokeReducer(pending, { type: "pick", kind: KIND })).toBe(pending);
    expect(lensInvokeReducer(pending, { type: "dismiss" })).toBe(pending);
    const failed = lensInvokeReducer(pending, { type: "refused", error: new Error("No") });
    expect(failed.phase).toBe("lens-invoke/refused");
    expect(lensInvokeReducer(failed, { type: "dismiss" })).toEqual(initial);
    expect(
      lensInvokeReducer(pending, {
        type: "succeeded",
        invoked: null,
        landing: lensLanding("spec", "row", KEY, undefined),
        refreshFailed: false,
      }).phase
    ).toBe("lens-invoke/success");
  });

  test("LI-12 lens-catalogue/loading: lazy read, held loading and cache shared across opens", async () => {
    const server = resource();
    const held = Promise.withResolvers<LensKindsRead>();
    server.api.listLensKinds.mockImplementation(() => held.promise);
    const { view, user } = draw(<InvokeHost api={server.api} />, server);
    const origin = required(view.container.querySelector<HTMLElement>("[data-node-row]"));
    expect(server.api.listLensKinds).not.toHaveBeenCalled();
    expect(server.api.getNodeLenses).not.toHaveBeenCalled();
    act(() => origin.focus());
    await user.click(screen.getByRole("button", { name: /^Lens$/ }));
    expect(screen.getByRole("menu")).toHaveTextContent("Loading");
    await act(async () => held.resolve(CATALOGUE));
    expect(await screen.findByRole("menuitem")).toHaveTextContent(KIND.words);
    expect(screen.getByRole("menuitem")).toHaveTextContent(KIND.sources[0]?.standard ?? "");
    await user.keyboard("{Escape}");
    expect(origin).toHaveFocus();
    await user.click(screen.getByRole("button", { name: /^Lens$/ }));
    expect(screen.getByRole("menuitem")).toBeVisible();
    expect(server.api.listLensKinds).toHaveBeenCalledTimes(1);
  });

  test("LI-12 lens-catalogue/failed: reason and Retry, then cached ordered kinds", async () => {
    const server = resource();
    server.api.listLensKinds.mockRejectedValueOnce(new Error("Catalogue unavailable"));
    const { user } = draw(<InvokeHost api={server.api} />, server);
    await user.click(screen.getByRole("button", { name: /^Lens$/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Catalogue unavailable");
    await user.click(screen.getByRole("button", { name: /^Retry$/ }));
    expect(await screen.findByRole("menuitem")).toHaveTextContent(KIND.words);
    expect(server.api.listLensKinds).toHaveBeenCalledTimes(2);
  });

  test("LI-12: menu keys keep catalogue order and Escape returns to the node", async () => {
    const server = resource();
    const second = { ...KIND, id: "second", words: "Second kind", sources: [] };
    server.api.listLensKinds.mockResolvedValueOnce({
      items: [KIND, second],
      total: 2,
      limit: 2,
      offset: 0,
    });
    const { view, user } = draw(<InvokeHost api={server.api} />, server);
    await user.click(screen.getByRole("button", { name: /^Lens$/ }));
    const first = await screen.findByRole("menuitem", { name: new RegExp(KIND.words) });
    expect(first).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("menuitem", { name: second.words })).toHaveFocus();
    await user.keyboard("{Home}");
    expect(first).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(view.container.querySelector('[data-node-id="comment-one"]')).toHaveFocus();
  });

  test("LI-13/14/17 lens-invoke/pending/success: one write, explicit re-read and focused row past fifty", async () => {
    const server = resource(Array.from({ length: 55 }, (_, index) => lens(index)));
    const held = Promise.withResolvers<LensInvoked>();
    server.api.invokeLens.mockImplementation(async () => {
      const answer = await held.promise;
      server.state.read = {
        ...server.state.read,
        lenses: [...(server.state.read.lenses ?? []), lens(100)],
      };
      return answer;
    });
    const { view, user } = draw(<InvokeHost api={server.api} />, server);
    await pickFirst(user);
    expect(screen.getByRole("status")).toHaveTextContent("Examining");
    expect(screen.getByRole("button", { name: /^Lens$/ })).toBeDisabled();
    await user.keyboard("{Enter}{Enter}");
    expect(server.api.invokeLens).toHaveBeenCalledTimes(1);
    expect(server.api.getNodeLenses).not.toHaveBeenCalled();
    await act(async () => held.resolve(invoked(lens(100))));
    await waitFor(() =>
      expect(view.container.querySelector('[data-node-id="lens-100"]')).toHaveFocus()
    );
    expect(server.api.getNodeLenses).toHaveBeenCalledTimes(1);
    expect(view.container.querySelector('[data-node-id="lens-100"]')).toHaveAttribute(
      "aria-level",
      "2"
    );
    expect(server.state.read.lenses).toHaveLength(56);
  });

  test("LI-15 lens-invoke/success in a filter: one linked sentence, source focus and no row", async () => {
    const server = resource();
    const { view, user } = draw(<InvokeHost api={server.api} view="verification" />, server);
    await pickFirst(user);
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Lens added."));
    expect(within(screen.getByRole("status")).getByRole("link")).toHaveAttribute(
      "href",
      lensGraphHref(KEY, "dispatch://lens/lens-100")
    );
    expect(view.container.querySelector('[data-node-id="comment-one"]')).toHaveFocus();
    expect(view.container.querySelectorAll('[data-node-type="lens"]')).toHaveLength(0);
    expect(server.api.getNodeLenses).toHaveBeenCalledTimes(1);
  });

  test("a lens invoked on Spec's visible row stays there and takes focus", async () => {
    const server = resource();
    const { view, user } = draw(<InvokeHost api={server.api} view="spec" />, server);
    await pickFirst(user);
    await waitFor(() =>
      expect(view.container.querySelector('[data-node-id="lens-100"]')).toHaveFocus()
    );
    expect(server.api.getNodeLenses).toHaveBeenCalledTimes(1);
    expect(view.container.querySelector('[data-node-type="lens"]')).not.toBeNull();
  });

  for (const gone of [false, true]) {
    test(`LI-16 lens-invoke/refused: ${gone ? "gone target" : "refusal"} stays at the source`, async () => {
      const server = resource();
      const message = gone ? "The target was deleted." : "Synthetic canonical lens refusal.";
      server.api.invokeLens.mockRejectedValueOnce(
        new ApiError(gone ? 409 : 400, {
          code: gone ? "NODE_GONE" : "LENS_REFUSED",
          error: message,
        })
      );
      const { view, user } = draw(<InvokeHost api={server.api} />, server);
      await pickFirst(user);
      expect(await screen.findByRole("alert")).toHaveTextContent(message);
      expect(screen.queryByText("Examining…")).toBeNull();
      expect(screen.getByRole("button", { name: /^Lens$/ })).toBeEnabled();
      expect(view.container.querySelector('[data-node-id="comment-one"]')).toHaveFocus();
      expect(view.container.querySelectorAll('[data-node-type="lens"]')).toHaveLength(0);
      expect(server.api.getNodeLenses).not.toHaveBeenCalled();
    });
  }

  for (const view of ["conversation", "graph"] as const) {
    test(`LI-19: ${view} memo keeps its identity and focuses the lens under its surface`, async () => {
      const server = resource([], MEMO);
      const { view: drawn, user } = draw(
        <InvokeHost address={MEMO} api={server.api} placement="memo" view={view} />,
        server
      );
      const memo = required(drawn.container.querySelector<HTMLElement>("[data-memo-surface]"));
      act(() => memo.focus());
      await pickFirst(user);
      await waitFor(() => expect(memo.querySelector("[data-memo-lens]")).toHaveFocus());
      expect(memo).toHaveAttribute("data-memo-node-id", "memo");
      expect(server.api.invokeLens.mock.calls[0]?.[1].on).toBe(MEMO);
      expect(drawn.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
      expect(server.api.getNodeLenses).toHaveBeenCalledTimes(1);
    });
  }

  for (const view of ["spec", "verification", "decisions", "plan"] as const) {
    test(`LI-20: a cold ${view} memo keeps focus with one Graph status link and no lens row`, async () => {
      const server = resource([], MEMO);
      const { view: drawn, user } = draw(
        <div style={{ width: 390 }}>
          <InvokeHost address={MEMO} api={server.api} placement="memo" view={view} />
        </div>,
        server
      );
      const memo = required(drawn.container.querySelector<HTMLElement>("[data-memo-surface]"));
      act(() => memo.focus());
      await pickFirst(user);
      await waitFor(() =>
        expect(within(memo).getByRole("status")).toHaveTextContent("Lens added.")
      );
      const status = within(memo).getByRole("status");
      expect(within(status).getByRole("link").getAttribute("href")).toContain("/graph");
      expect(memo).toHaveFocus();
      expect(memo.querySelectorAll('[role="status"]')).toHaveLength(1);
      expect(memo.querySelectorAll("[data-memo-lens], [data-node-row]")).toHaveLength(0);
      expect(lensLanding(view, "memo", KEY, "dispatch://lens/lens-100").kind).toBe("status");
    });
  }
});
