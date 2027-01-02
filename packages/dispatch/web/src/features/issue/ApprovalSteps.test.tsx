import { beforeAll, expect, jest, test } from "bun:test";
import type { ArtifactApprovalWithTrees, ArtifactWithTrees } from "@legion/contracts";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries } from "../../__tests__/query-provider";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ApprovalSteps } from "./ApprovalSteps";
import type { StepEntry } from "./gated-steps";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SPEC_ID = "artifact-spec";
const VERIFICATION_ID = "artifact-verification";

type UncarriedApproval = Omit<ArtifactApprovalWithTrees, "carries_version">;

function doc(id: string, name: string, approval?: UncarriedApproval): ArtifactWithTrees {
  return {
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: "CORE-1",
    kind: "doc",
    name,
    primary: id === SPEC_ID,
    project: "CORE",
    ref_key: `CORE-1/${name}`,
    session_id: null,
    slug: name.replace(".", "-"),
    versions: [],
    ...(approval === undefined ? {} : { approval: { ...approval, carries_version: null } }),
  };
}

function specEntry(approval?: UncarriedApproval): StepEntry {
  return { document: doc(SPEC_ID, "spec.md", approval), label: "Spec", step: "spec" };
}

function verificationEntry(approval?: UncarriedApproval): StepEntry {
  return {
    document: doc(VERIFICATION_ID, "verification.md", approval),
    label: "Verification",
    step: "criteria",
  };
}

function renderSteps(entries: StepEntry[]) {
  return renderWithQueries(<ApprovalSteps entries={entries} primaryArtifactId={SPEC_ID} />);
}

function stepItem(view: { container: HTMLElement }, step: string): HTMLElement {
  const item = view.container.querySelector(`[data-approval-step="${step}"]`);
  if (item === null) {
    throw new Error(`no step item for ${step}`);
  }
  return item as HTMLElement;
}

test("lists one named item per entry, in the entries' order, under one Approvals list", () => {
  const view = renderSteps([
    specEntry({ latest_version: 2, state: "approved", version: 2 }),
    verificationEntry({ latest_version: 1, state: "awaiting" }),
  ]);
  try {
    const list = screen.getByRole("list", { name: "Approvals" });
    expect(list.dataset.testid).toBe("issue-approval-steps");
    const steps = [...view.container.querySelectorAll("[data-approval-step]")].map(
      (item) => (item as HTMLElement).dataset.approvalStep
    );
    expect(steps).toEqual(["spec", "criteria"]);
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["SpecApproved v2Request changes", "VerificationAwaiting approval"]);
  } finally {
    view.unmount();
  }
});

test("each approval state reads as that step's state", () => {
  const cases: Array<[UncarriedApproval, string]> = [
    [{ latest_version: 1, state: "draft" }, "Not requested"],
    [{ latest_version: 1, state: "awaiting" }, "Awaiting approval"],
    [{ latest_version: 3, state: "approved", version: 3 }, "Approved v3"],
    [{ latest_version: 4, state: "stale", version: 3 }, "Approved v3 · changed since"],
    [{ latest_version: 2, state: "changes_requested", version: 2 }, "Changes requested"],
  ];
  for (const [approval, label] of cases) {
    const view = renderSteps([verificationEntry(approval)]);
    try {
      expect(within(stepItem(view, "criteria")).getByText(label)).not.toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a step with no document and a document with no approval both read Not requested", () => {
  const view = renderSteps([
    { document: undefined, label: "Verification", step: "criteria" },
    specEntry(undefined),
  ]);
  try {
    expect(within(stepItem(view, "criteria")).getByText("Not requested")).not.toBeNull();
    expect(within(stepItem(view, "spec")).getByText("Not requested")).not.toBeNull();
    expect(screen.queryAllByRole("button")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("the primary document's entry carries the actions and no other entry does", () => {
  const view = renderSteps([
    verificationEntry({ latest_version: 1, state: "awaiting" }),
    specEntry({ latest_version: 1, state: "awaiting" }),
  ]);
  try {
    const spec = within(stepItem(view, "spec"));
    expect(spec.getByRole("button", { name: "Approve" })).not.toBeNull();
    expect(spec.getByRole("button", { name: "Request changes" })).not.toBeNull();
    const verification = within(stepItem(view, "criteria"));
    expect(verification.queryByRole("button", { name: "Approve" })).toBeNull();
    expect(verification.queryByRole("button", { name: "Request changes" })).toBeNull();
    expect(screen.getAllByRole("button", { name: "Approve" })).toHaveLength(1);
    expect(screen.getAllByRole("button", { name: "Request changes" })).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("a draft primary document reads `Not requested` and carries no actions", () => {
  const view = renderSteps([specEntry({ latest_version: 1, state: "draft" })]);
  try {
    expect(within(stepItem(view, "spec")).getByText("Not requested")).not.toBeNull();
    expect(screen.queryByRole("button", { name: "Approve" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Request changes" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a changes-requested step says who sent it back, on which version, and why", async () => {
  const view = renderSteps([
    verificationEntry({
      by: { id: "alice", kind: "user" },
      latest_version: 3,
      reason: "Name the rollback step.",
      state: "changes_requested",
      version: 2,
    }),
    specEntry({ latest_version: 1, state: "awaiting" }),
  ]);
  try {
    const line = view.container.querySelector('[data-approval-step-reason="criteria"]');
    await waitFor(() =>
      expect(line?.textContent).toBe(
        "Verification: alice requested changes on v2 · Name the rollback step."
      )
    );
    expect(line?.getAttribute("title")).toBeNull();
    expect(view.container.querySelector('[data-approval-step-reason="spec"]')).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a reason line leaves out an absent reason and an absent reviewer", async () => {
  const view = renderSteps([
    verificationEntry({
      by: { id: "alice", kind: "user" },
      latest_version: 2,
      state: "changes_requested",
      version: 2,
    }),
    specEntry({
      latest_version: 4,
      reason: "Split the rollout.",
      state: "changes_requested",
      version: 4,
    }),
  ]);
  try {
    expect(
      view.container.querySelector('[data-approval-step-reason="criteria"]')?.textContent
    ).toBe("Verification: alice requested changes on v2");
    await waitFor(() =>
      expect(view.container.querySelector('[data-approval-step-reason="spec"]')?.textContent).toBe(
        "Spec: Changes requested on v4 · Split the rollout."
      )
    );
  } finally {
    view.unmount();
  }
});

test("a reason that holds markdown is drawn by the renderer", async () => {
  const view = renderSteps([
    specEntry({
      latest_version: 4,
      reason: "See [the plan](https://example.test/plan) **first**.",
      state: "changes_requested",
      version: 4,
    }),
  ]);
  try {
    const line = view.container.querySelector('[data-approval-step-reason="spec"]');
    await waitFor(() =>
      expect(line?.textContent).toBe("Spec: Changes requested on v4 · See the plan first.")
    );
    expect(within(line as HTMLElement).getByRole("link", { name: "the plan" })).toHaveAttribute(
      "href",
      "https://example.test/plan"
    );
  } finally {
    view.unmount();
  }
});

test("a changes-requested step's reason is drawn from the tree the issue read sends", async () => {
  const tree = displayTree("Name the **rollback** step, as v1 had it.");
  const parses = countEngineParses();
  try {
    const view = renderSteps([
      specEntry({
        latest_version: 2,
        reason: "Name the **rollback** step.",
        reason_tree: tree,
        state: "changes_requested",
        version: 2,
      }),
    ]);
    try {
      const line = view.container.querySelector('[data-approval-step-reason="spec"]');
      await waitFor(() =>
        expect(line?.textContent).toBe(
          "Spec: Changes requested on v2 · Name the rollback step, as v1 had it."
        )
      );
      expect(line?.querySelector("strong")?.textContent).toBe("rollback");
      expect(parses.count()).toBe(0);
    } finally {
      view.unmount();
    }
  } finally {
    parses.restore();
  }
});

test("Approve in the steps, landed past the write deadline, hands the focus on when its read takes Approve away", async () => {
  jest.useFakeTimers();
  const client = signedInClient();
  let state: "approved" | "awaiting" = "awaiting";
  const reread = Promise.withResolvers<void>();
  const review = Promise.withResolvers<unknown>();
  const reviews = answerRoute("POST", "/api/v1/artifacts/*/versions/*/reviews").mockImplementation(
    () => review.promise
  );
  function Steps() {
    const { data } = useQuery({
      queryFn: async () => {
        if (state === "approved") await reread.promise;
        return [specEntry({ latest_version: 1, state })];
      },
      queryKey: ["issue", "CORE-1"],
    });
    return (
      <main>
        <button type="button">Back</button>
        {data === undefined ? null : <ApprovalSteps entries={data} primaryArtifactId={SPEC_ID} />}
      </main>
    );
  }
  const view = render(<Steps />, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>{children}</MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    ),
  });
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const user = userOnFakeClock();
    await tick(100);
    const approve = screen.getByRole("button", { name: "Approve" });
    act(() => approve.focus());
    await user.keyboard("{Enter}");
    expect(reviews).toHaveBeenCalled();
    expect(approve).toHaveAttribute("aria-disabled", "true");
    await tick(SEND_DEADLINE_MS + 10_000, 5_000);
    state = "approved";
    await act(async () => review.resolve({ id: "review-1", state: "approved" }));
    await tick(2_000);
    await act(async () => reread.resolve());
    await tick(100);
    expect(approve).not.toBeInTheDocument();
    expect(
      document.activeElement === screen.queryByRole("button", { name: "Request changes" }),
      `Focus was ${document.activeElement?.getAttribute("aria-label") || document.activeElement?.textContent || document.activeElement?.tagName}`
    ).toBe(true);
  } finally {
    await act(async () => {
      review.resolve({});
      reread.resolve();
    });
    realClock();
    stopFixup();
    view.unmount();
    client.clear();
    reviews.mockRestore();
  }
});
