import { expect, test } from "bun:test";
import { type RenderResult, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import type { IssueDetails, UserIssueState } from "../../api/types";
import { LAYOUT_GROUP_MAX } from "../../components/CappedGroup";
import { BlockedByControl } from "../issue/BlockedByControl";
import { IssueParentForm, IssueRouteForm } from "../issue/IssueHeaderForms";
import { useIssueBlockedBy } from "../issue/useIssueBlockedBy";
import { issue as marginIssue } from "../margin/margin-fixture";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useDialog } from "../shell/useDialog";
import { blockedByControlName } from "./details-names";
import { PROPERTY_LABELS } from "./page-structure";
import { draw, undraw } from "./shared-controls-fixture";
import { useIssueHeaderWrites } from "./useIssueHeaderWrites";

/** The issue whose fields the forms edit: the margin fixture's issue, waiting on none, with no
 *  documents, as `shared-controls.options.test.tsx` builds its own. */
const issue: IssueDetails = {
  ...marginIssue,
  artifacts: [],
  blocked_by: [],
  last_seq: 250,
  primary_artifact_id: "",
  status: "todo",
};

const state: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };

/** The blocked-by row's control as the sidebar draws it (`issue/IssueSidebarGroups.tsx`): the
 *  list typed into it and whether its editor is open are the page's, and its write is the
 *  page's own. */
function BlockedByRow(): ReactNode {
  const [draft, setDraft] = useState("");
  const [editing, setEditing] = useState(false);
  const write = useIssueBlockedBy(issue.key, () => setEditing(false));
  return (
    <BlockedByControl
      draft={draft}
      editing={editing}
      issue={issue}
      listMax={LAYOUT_GROUP_MAX}
      onDraft={setDraft}
      onEditing={setEditing}
      write={write}
    />
  );
}

/** A property of the issue the sidebar opens an editor for, one at a time: the two the reader
 *  types rather than picks (`issue/IssueHeaderForms.tsx`). */
type IssueField = "parent" | "route";

/** The sidebar's editor of `field`, open as its row opens it, on the drafts of the page's
 *  `useIssueHeaderWrites`, and closed by its own Cancel or Escape. Each case draws it inside
 *  the page's surface (`draw`'s "inside"), as the page's slot draws the sidebar, so each box is
 *  named by the page's word for its row. */
function OpenFieldForm({ field }: { field: IssueField }): ReactNode {
  const writes = useIssueHeaderWrites(issue, state);
  const [open, setOpen] = useState(true);
  const close = () => setOpen(false);
  const form = {
    drafts: writes.drafts,
    isClosed: false,
    onCancel: close,
    onSaved: close,
    saving: writes.updateIssue.isPending,
  };
  if (!open) return null;
  return field === "route" ? (
    <IssueRouteForm {...form} />
  ) : (
    <IssueParentForm {...form} project={issue.project} />
  );
}

/** A form a reader types a draft in whose own Escape closes it. */
interface TypedForm {
  /** The form, for a failure's message. */
  readonly name: string;
  /** The form as the page draws it, open or not yet. */
  readonly node: ReactNode;
  /** The name of the form's box. */
  readonly box: string;
  /** What the reader types in the box. */
  readonly draft: string;
  /** Opens the form, if it is not open. */
  readonly open: (view: RenderResult, user: UserEvent) => Promise<void>;
}

/** The sidebar's two typed editors, the route's and the parent's. */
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

/** Every form a reader types a draft in: the blocked-by editor and the sidebar's two. */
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

// An Escape that ends an IME composition gives up what the reader was composing, not the form they
// compose in. Chromium and Firefox mark that press `isComposing`; Safari sends it after the
// composition's end, unmarked, with keyCode 229 (`inputMethodKey`). Each of the sidebar's
// editors stays open on Safari's press, with the draft and the focus in its box, and marks the
// press taken, so the page's own Escape passes over it too; a plain Escape then closes the editor,
// marked taken. The blocked-by editor takes the same keys, marked either way, in the sidebar's
// Blocked by row. The title is the one the verification's `c-units` names.
test("the Escape that ends an input method's composition closes neither form", async () => {
  const user = userEvent.setup();
  for (const form of FIELD_FORMS) {
    // Each Escape pressed, read once its press is over for whether a handler marked it taken.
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

/** Details as a phone draws it: a sheet of the key registry's (`useDialog`), which Escape closes
 *  through its `dialog.close` binding wherever the focus is in it, a field included. */
function Sheet({ children }: { children: ReactNode }): ReactNode {
  const [open, setOpen] = useState(true);
  const dialog = useDialog<HTMLDivElement>({ onClose: () => setOpen(false), open });
  return open ? (
    <div aria-label={SHEET} ref={dialog.containerRef} role="dialog">
      {children}
    </div>
  ) : null;
}

/** The sheet's name. */
const SHEET = "Details";

// On a phone each form stands in Details' sheet, which the key registry closes on Escape, after the
// form has heard the press. Safari's Escape that ends a composition closes neither the form nor
// the sheet around it; a plain Escape closes the form and leaves the sheet open.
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
