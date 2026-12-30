import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { signedInClient } from "../../__tests__/reloaded-write";
import { ApiError, api } from "../../api/client";
import type { Artifact, DispatchEvent } from "../../api/types";
import { firstFocusableIn } from "../../components/focus-place";
import { ActivityTab } from "../activity/ActivityTab";
import ConversationTreeTab from "../conversation-tree/ConversationTreeTab";
import TreeViewTab from "../conversation-tree/TreeViewTab";
import { samplePage } from "../conversation-tree/tree-fixtures";
import { TREE_WORDS } from "../conversation-tree/tree-words";
import { DeliverySettingsForm } from "../delivery/DeliverySettingsForm";
import { CollaboratorsTab } from "../issue/CollaboratorsTab";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { PlanTab } from "../plan/PlanTab";
import { takesText } from "../shell/keymap";
import { VerificationTab } from "../verification/VerificationTab";
import { useKeyedWrite } from "./useKeyedWrite";

const spies: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

const role = (name: "plan" | "verification"): Artifact => ({
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: `artifact-${name}`,
  issue_key: "CORE-1",
  kind: "doc",
  name: `${name}.md`,
  primary: false,
  project: "CORE",
  ref_key: `CORE-1/${name}-md`,
  role: name,
  session_id: null,
  slug: `${name}-md`,
  versions: [],
});

const event = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-09-09T00:00:00Z",
  id: 1,
  issue_key: "CORE-1",
  notify: false,
  payload: { from: null, to: "2026-09-12" },
  seq: 1,
  type: "issue.due_date_changed",
} as unknown as DispatchEvent;

const task = {
  from: 0,
  id: "t1",
  references: { asks: 0, comments: 0 },
  to: 4,
  token: "sha256:t1",
  type: "plan_task",
};

const check = {
  artifact_id: "artifact-verification",
  block_id: "c1",
  compared_with: [],
  issue_key: "CORE-1",
  negative_control: "Delete the tab and the check fails.",
  pass_stands: { answer: "no" },
  ref: "dispatch://CORE-1/artifact/verification-md#b-c1",
  results: [],
  run: "bun test",
  sha256: "sha256",
  surface: "cli",
  text: "The tab lists the checks",
  version: 1,
  when: "before_merge",
};

const PANELS = {
  Collaborators: {
    draw: () => <CollaboratorsTab issueKey="CORE-1" />,
    message: "Couldn't load who worked this issue.",
    part: "main",
    reads: () =>
      spyOn(api, "getIssueCollaborators").mockResolvedValue({
        agents: [
          {
            kind: "session",
            last_at: "2026-10-01T00:00:00Z",
            legion: null,
            reasons: ["posted"],
            session_id: "s1",
            title: "Planner",
          },
        ],
        legion_registry: "available",
        people: [],
      } as never),
  },
  "The delivery settings": {
    draw: () => <DeliverySettingsForm />,
    message: "Couldn't load the delivery settings.",
    part: "main",
    reads: () => spyOn(api, "getDeliverySettings").mockResolvedValue(null as never),
  },
  Activity: {
    draw: () => <ActivityTab issueKey="CORE-1" state={{}} />,
    message: "Could not load the activity.",
    part: "main",
    reads: () => spyOn(api, "getIssueEvents").mockResolvedValue([event]),
  },
  "A view of the conversation tree": {
    draw: () => (
      <TreeViewTab
        hrefOf={(row) => `#${row}`}
        isClosed={false}
        issueKey="CORE-1"
        onOpen={() => {}}
        view="spec"
        visible
      />
    ),
    message: TREE_WORDS.failed,
    part: "[data-tree-view]",
    reads: () => spyOn(api, "get").mockResolvedValue(samplePage() as never),
  },
  "The conversation tree": {
    draw: () => <ConversationTreeTab isClosed={false} issueKey="CORE-1" />,
    message: TREE_WORDS.failed,
    part: "[role=tree]",
    reads: () => spyOn(api, "get").mockResolvedValue(samplePage() as never),
  },
  Plan: {
    draw: () => <PlanTab artifact={role("plan")} issueKey="CORE-1" />,
    message: "Could not load the plan's tasks.",
    part: '[data-testid="plan-tasks"]',
    reads: () => spyOn(api, "getArtifactBlocks").mockResolvedValue([task]),
  },
  Verification: {
    draw: () => <VerificationTab artifact={role("verification")} issueKey="CORE-1" />,
    message: "Could not load the checks.",
    part: "main",
    reads: () =>
      spyOn(api, "getIssueResults").mockResolvedValue({
        checks: [check],
        issue: "CORE-1",
        verification_artifact_id: "artifact-verification",
      } as never),
  },
};

function PriorityKey({ saved }: { readonly saved: Promise<unknown> }): ReactNode {
  const { mutate } = useKeyedWrite({
    inline: true,
    label: () => "Priority",
    method: "PATCH",
    write: () => saved,
  });
  useEffect(() => {
    const onKey = ({ key }: KeyboardEvent) => {
      if (key === "2") mutate();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [mutate]);
  return null;
}

test.each(Object.keys(PANELS) as (keyof typeof PANELS)[])(
  "%s hands the focus to its error's Retry when Dispatch refuses the read after a save made by a key",
  async (name) => {
    const { draw, message, part, reads } = PANELS[name];
    const read = reads();
    const none = async () => ({ issue: "CORE-1", tasks: [] });
    spies.push(
      read,
      spyOn(api, "listSteps").mockImplementation(none as never),
      spyOn(api, "listIssueAsks").mockResolvedValue([]),
      spyOn(api, "getReferences").mockResolvedValue({ groups: [] } as never),
      spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never)
    );
    const saved = Promise.withResolvers<unknown>();
    const client = signedInClient();
    const stopFixup = emulateChromiumFocusFixup();
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <main>
            {draw()}
            <PriorityKey saved={saved.promise} />
          </main>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const held = await waitFor(() => {
        const drawn = view.container.querySelector(part);
        const first =
          drawn === null ? undefined : firstFocusableIn(drawn, (control) => !takesText(control));
        if (first === undefined) throw new Error(`${name} draws no control`);
        return first;
      });
      act(() => held.focus());
      await userEvent.setup().keyboard("2");
      await act(async () => saved.resolve({}));
      await afterFrameAndTasks();
      expect(held).toHaveFocus();
      read.mockRejectedValue(new ApiError(403, { code: "FORBIDDEN", error: "not your project" }));
      await act(() => client.invalidateQueries());
      await screen.findByText(message);
      await waitFor(() => expect(screen.getByRole("button", { name: "Retry" })).toHaveFocus());
    } finally {
      stopFixup();
      view.unmount();
      client.clear();
    }
  }
);
