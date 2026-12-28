import { beforeAll, expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerArtifactReviews, answerAskDeclines } from "../../__tests__/send-answers";
import type { Artifact, ArtifactReview, Ask } from "../../api/types";
import { endPressOnLeaving, pressOfWrite, takeFocusOfReplaced } from "../../components/focus-place";
import { openAsk } from "../ask-body/ask-body-fixture";
import { DeclineControl } from "../ask-body/DeclineControl";
import { ApprovalChip } from "../doc/ApprovalChip";
import { NameVersionDialog } from "../doc/NameVersionDialog";
import { ParentStatusDialog } from "../issue/parent-status/ParentStatusDialog";
import { UnsubscribeDialog } from "../issue/UnsubscribeDialog";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { EpicNameDialog } from "../project/EpicNameDialog";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { EditTokenDialog, NewTokenDialog } from "../settings/AgentTokenDialogs";
import { ACT_AS_YOU } from "../settings/dispatch-scope-choices";
import { useKeyedWrite } from "./useKeyedWrite";

beforeAll(warmMarkdownRenderer);

interface Save {
  readonly close: () => void;
  readonly save: () => void;
  readonly saving: boolean;
}

interface DialogRow {
  readonly closes: "at its press" | "once its save lands";
  readonly dialog: (save: Save) => ReactNode;
  readonly fill?: (dialog: ReturnType<typeof within>, user: UserEvent) => Promise<void>;
  readonly press: string;
}

const ask: Ask = openAsk({ id: "ask-1", question: "Which mirror?" });

const document_: Artifact = {
  approval: { carries_version: null, latest_version: 3, state: "awaiting" },
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "Design notes",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/design-notes",
  session_id: null,
  slug: "design-notes",
  versions: [],
};

const review: ArtifactReview = {
  actor: { id: "alice", kind: "user" },
  artifact_id: document_.id,
  ask_id: null,
  carries_version: null,
  content_sha256: null,
  content_sha256_source: null,
  created_at: "2026-09-11T00:00:00Z",
  id: "review-1",
  kind: "person",
  reason: "Needs another pass",
  state: "changes_requested",
  version: 3,
};

const DIALOGS: Record<string, DialogRow> = {
  "a parent's status": {
    closes: "once its save lands",
    dialog: ({ close, save, saving }) => (
      <ParentStatusDialog
        question={{
          changed: [],
          choices: [{ check: { changed: [], state: "ready" }, option: "include_children" }],
          choose: save,
          close,
          issues: [],
          key: "CORE-1",
          refusal: undefined,
          status: "done",
          writing: saving ? "include_children" : undefined,
        }}
      />
    ),
    press: "Move them with it",
  },
  "the delete of a document": {
    closes: "once its save lands",
    dialog: ({ close, save, saving }) => (
      <ConfirmDialog
        body="It is gone for good."
        busyLabel={saving ? "Deleting…" : undefined}
        confirmLabel="Delete"
        onCancel={close}
        onConfirm={save}
        title="Delete Design notes?"
      />
    ),
    press: "Delete",
  },
  "a project's new owner": {
    closes: "at its press",
    dialog: ({ close, save }) => (
      <ConfirmDialog
        body="Give ownership of CORE to bob?"
        confirmLabel="Transfer ownership"
        onCancel={close}
        onConfirm={save}
        title="Transfer ownership?"
      />
    ),
    press: "Transfer ownership",
  },
  "the end of a subscription": {
    closes: "at its press",
    dialog: ({ close, save }) => (
      <UnsubscribeDialog message="Unsubscribe planner?" onCancel={close} onConfirm={save} />
    ),
    press: "Confirm",
  },
  "an epic's name": {
    closes: "at its press",
    dialog: ({ close, save }) => (
      <EpicNameDialog
        onCancel={close}
        onSubmit={save}
        submitLabel="Create epic"
        title="Name the new epic"
      />
    ),
    fill: (dialog, user) => user.type(dialog.getByLabelText("Name"), "Moorings"),
    press: "Create epic",
  },
  "a version's name": {
    closes: "once its save lands",
    dialog: ({ close, save, saving }) => (
      <NameVersionDialog error={null} onClose={close} onSave={save} open saving={saving} />
    ),
    fill: (dialog, user) => user.type(dialog.getByLabelText("What changed?"), "The second draft"),
    press: "Save",
  },
  "a new agent token": {
    closes: "once its save lands",
    dialog: ({ close, save, saving }) => (
      <NewTokenDialog
        callerPending={false}
        limited={false}
        minting={saving}
        offered={[ACT_AS_YOU]}
        onCancel={close}
        onLabelChange={() => undefined}
        onMint={save}
        projectError={false}
        projectKeys={["CORE"]}
        refusal={null}
      />
    ),
    fill: (dialog, user) => user.type(dialog.getByLabelText("Label"), "Build machine"),
    press: "Create token",
  },
  "an agent token's scopes": {
    closes: "once its save lands",
    dialog: ({ close, save, saving }) => (
      <EditTokenDialog
        live
        now={Date.parse("2026-12-01T00:00:00Z")}
        offered={[ACT_AS_YOU]}
        onCancel={close}
        onSave={save}
        refusal={null}
        saving={saving}
        token={{
          created_at: "2026-11-01T00:00:00Z",
          expires_at: "2027-01-01T00:00:00Z",
          id: "token-1",
          last_used_at: null,
          name: "Build machine",
          projects: [],
          revoked_at: null,
          scopes: [],
          prefix: "AbCdEf12",
        }}
      />
    ),
    fill: (dialog, user) => user.click(dialog.getByRole("checkbox", { name: /^Act as you/ })),
    press: "Save",
  },
  "a declined question": {
    closes: "once its save lands",
    dialog: ({ close }) => <DeclineControl ask={ask} onOpenChange={close} open />,
    press: "Decline to answer",
  },
};

function Failed(): ReactNode {
  return (
    <main>
      <button
        ref={(control) => {
          if (control !== null) takeFocusOfReplaced(control);
        }}
        type="button"
      >
        Retry
      </button>
    </main>
  );
}

function Host({ attempt, row }: { attempt: () => Promise<unknown>; row: DialogRow }): ReactNode {
  const [open, setOpen] = useState(false);
  const write = useKeyedWrite({
    inline: true,
    label: () => row.press,
    method: "PATCH",
    write: () => attempt(),
  });
  const close = () => setOpen(false);
  return (
    <main>
      <button onClick={() => setOpen(true)} type="button">
        Open
      </button>
      <button type="button">Next</button>
      {open
        ? row.dialog({
            close,
            save: () => {
              if (row.closes === "at its press") close();
              write.mutateAsync().then(close, () => undefined);
            },
            saving: write.isPending,
          })
        : null}
    </main>
  );
}

async function focusAfterFailure(
  page: ReactNode,
  { fill, press }: Pick<DialogRow, "fill" | "press">,
  { goesOn, land, opener }: { goesOn: boolean; land: () => void; opener: string }
): Promise<string | null | undefined> {
  const client = signedInClient();
  const ui = (shown: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>{shown}</QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(ui(page));
  try {
    const user = userEvent.setup();
    const control = await screen.findByRole("button", { name: opener });
    act(() => control.focus());
    await user.keyboard("{Enter}");
    const dialog = within(await screen.findByRole("dialog"));
    await fill?.(dialog, user);
    act(() => dialog.getByRole("button", { name: press }).focus());
    await user.keyboard("{Enter}");
    await act(async () => land());
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(pressOfWrite()).toBeNull());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(control);
    if (goesOn) await user.tab();
    view.rerender(ui(<Failed />));
    const focused = document.activeElement;
    return focused === document.body ? "the page" : focused?.textContent;
  } finally {
    disarm();
    endPressOnLeaving();
    view.unmount();
    client.clear();
  }
}

const READERS = [
  ["hands the focus to an error that takes the page's place after it", false, "Retry"],
  [
    "leaves a reader who has tabbed on alone when an error takes the page's place",
    true,
    "the page",
  ],
] as const;

for (const [name, row] of Object.entries(DIALOGS)) {
  test.each(READERS)(`${name}, saved from its dialog, %s`, async (_reader, goesOn, lands) => {
    const answer = Promise.withResolvers<unknown>();
    const decline = answerAskDeclines().mockReturnValue(answer.promise as Promise<Ask>);
    try {
      const page = <Host attempt={() => answer.promise} row={row} />;
      const land = () => answer.resolve(ask);
      expect(await focusAfterFailure(page, row, { goesOn, land, opener: "Open" })).toBe(lands);
    } finally {
      decline.mockRestore();
    }
  });
}

test.each(READERS)(
  "a request for changes, sent from its dialog, %s",
  async (_reader, goesOn, lands) => {
    const answer = Promise.withResolvers<ArtifactReview>();
    const reviews = answerArtifactReviews().mockReturnValue(answer.promise);
    try {
      const page = (
        <main>
          <ApprovalChip artifact={document_} read={["artifact", document_.id]} variant="header" />
          <button type="button">Next</button>
        </main>
      );
      const fill = (dialog: ReturnType<typeof within>, user: UserEvent) =>
        user.type(dialog.getByLabelText("Reason"), "Needs another pass");
      const land = () => answer.resolve(review);
      const press = "Request changes";
      expect(
        await focusAfterFailure(page, { fill, press }, { goesOn, land, opener: "Request changes" })
      ).toBe(lands);
    } finally {
      reviews.mockRestore();
    }
  }
);
