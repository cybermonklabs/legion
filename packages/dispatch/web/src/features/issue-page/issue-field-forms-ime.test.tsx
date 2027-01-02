import { expect, test } from "bun:test";
import type { IssueDetails } from "@legion/contracts";
import { type RenderResult, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import type { UserIssueState } from "../../api/types";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useDialog } from "../../hooks/useDialog";
import { issue as marginIssue } from "../margin/margin-fixture";
import { BlockedByControl } from "./BlockedByControl";
import { blockedByControlName } from "./details-names";
import { type IssueField, IssueFieldForms } from "./IssueFieldForms";
import { PROPERTY_LABELS } from "./property-labels";
import { draw, undraw } from "./shared-controls-fixture";
import { useIssueBlockedBy } from "./useIssueBlockedBy";
import { useIssueHeaderWrites } from "./useIssueHeaderWrites";

const issue: IssueDetails = {
  ...marginIssue,
  artifacts: [],
  blocked_by: [],
  last_seq: 250,
  primary_artifact_id: "",
  status: "todo",
};

const state: UserIssueState = { pinned_items: [], last_read_seq: 0, pinned: false, seq: 0 };

function BlockedByRow(): ReactNode {
  const [draft, setDraft] = useState("");
  const [editing, setEditing] = useState(false);
  const write = useIssueBlockedBy(issue.key, () => setEditing(false));
  return (
    <BlockedByControl
      draft={draft}
      editing={editing}
      issue={issue}
      onDraft={setDraft}
      onEditing={setEditing}
      titleOf={() => undefined}
      write={write}
    />
  );
}

function OpenFieldForm({ field }: { field: IssueField }): ReactNode {
  const writes = useIssueHeaderWrites(issue, state);
  const [open, setOpen] = useState<IssueField | null>(field);
  return (
    <IssueFieldForms
      field={open}
      isClosed={false}
      issue={issue}
      onClose={() => setOpen(null)}
      writes={writes}
    />
  );
}

interface TypedForm {
  readonly name: string;
  readonly node: ReactNode;
  readonly box: string;
  readonly draft: string;
  readonly open: (view: RenderResult, user: UserEvent) => Promise<void>;
}

const FIELD_FORMS: readonly TypedForm[] = (
  [
    ["route", PROPERTY_LABELS.route, "role:reviewer"],
    ["parent", PROPERTY_LABELS.parent, "CORE-12"],
  ] as const
).map(
  ([field, box, draft]): TypedForm => ({
    box,
    draft,
    name: `the ${field} editor`,
    node: <OpenFieldForm field={field} />,
    open: async () => undefined,
  })
);

const TYPED_FORMS: readonly TypedForm[] = [
  {
    box: `Issues ${issue.key} waits on`,
    draft: "CORE-2",
    name: "the blocked-by editor",
    node: <BlockedByRow />,
    open: async (view, user) => {
      await user.click(
        within(view.container).getByRole("button", { name: blockedByControlName(issue.key, 0) })
      );
    },
  },
  ...FIELD_FORMS,
];

test("the Escape that ends an input method's composition closes neither form", async () => {
  const user = userEvent.setup();
  for (const form of FIELD_FORMS) {
    const presses: KeyboardEvent[] = [];
    const record = (event: KeyboardEvent) => {
      if (event.key === "Escape") presses.push(event);
    };
    document.addEventListener("keydown", record, true);
    const view = draw(form.node, "inside");
    try {
      const scope = within(view.container);
      await form.open(view, user);
      const box = scope.getByRole<HTMLInputElement>("textbox", { name: form.box });
      await waitFor(() => expect(document.activeElement).toBe(box));
      await user.clear(box);
      await user.keyboard(form.draft);
      expect(box.value).toBe(form.draft);

      pressInputMethodKey(box, "Escape", KEY_CODE_229);
      expect(
        scope.queryByRole("textbox", { name: form.box }),
        `the Escape that ended a composition closed ${form.name}`
      ).toBe(box);
      expect(box.value, `the Escape that ended a composition threw ${form.name}'s draft away`).toBe(
        form.draft
      );
      expect(
        document.activeElement,
        `the Escape that ended a composition moved the focus out of ${form.name}`
      ).toBe(box);
      expect(
        presses.map((event) => event.defaultPrevented),
        `${form.name} left the Escape that ended a composition unmarked`
      ).toEqual([true]);

      await user.keyboard("{Escape}");
      expect(
        scope.queryByRole("textbox", { name: form.box }),
        `a plain Escape left ${form.name} open`
      ).toBeNull();
      expect(
        presses.map((event) => event.defaultPrevented),
        `${form.name} left a plain Escape unmarked`
      ).toEqual([true, true]);
    } finally {
      document.removeEventListener("keydown", record, true);
      undraw(view);
    }
  }
});

function Sheet({ children }: { children: ReactNode }): ReactNode {
  const [open, setOpen] = useState(true);
  const dialog = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return open ? (
    <div aria-label={SHEET} ref={dialog.containerRef} role="dialog">
      {children}
    </div>
  ) : null;
}

const SHEET = "Details";

test("the Escape that ends an input method's composition in a dialog closes neither the form nor the dialog", async () => {
  const user = userEvent.setup();
  for (const form of TYPED_FORMS) {
    const view = draw(
      <KeymapProvider>
        <Sheet>{form.node}</Sheet>
      </KeymapProvider>,
      "inside"
    );
    try {
      const scope = within(view.container);
      await form.open(view, user);
      const box = scope.getByRole<HTMLInputElement>("textbox", { name: form.box });
      await waitFor(() => expect(document.activeElement).toBe(box));
      await user.clear(box);
      await user.keyboard(form.draft);

      pressInputMethodKey(box, "Escape", KEY_CODE_229);
      expect(
        scope.queryByRole("dialog", { name: SHEET }),
        `the Escape that ended a composition in ${form.name} closed the sheet`
      ).not.toBeNull();
      expect(
        scope.queryByRole("textbox", { name: form.box }),
        `the Escape that ended a composition closed ${form.name}`
      ).toBe(box);
      expect(box.value).toBe(form.draft);

      await user.keyboard("{Escape}");
      expect(
        scope.queryByRole("textbox", { name: form.box }),
        `a plain Escape left ${form.name} open`
      ).toBeNull();
      expect(
        scope.queryByRole("dialog", { name: SHEET }),
        `a plain Escape in ${form.name} closed the sheet with it`
      ).not.toBeNull();
    } finally {
      undraw(view);
    }
  }
});
