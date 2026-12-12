import { useKeymap } from "@legion/design/shell/keymap";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { primarySpec } from "../../../api/issue-cache";
import { userStateQuery } from "../../../api/queries";
import { labelsControlName } from "../../issue/IssueLabels";
import { stateForIssue } from "../../issue/pins";
import { useMargin } from "../../margin/margin-context";
import { DETAILS_ROW_ATTRIBUTE, useOpenDetailsAt } from "../details-rows";
import type { IssueField } from "../IssueFieldForms";
import { IssueMarginPanel } from "../IssueMargin";
import {
  DETAILS_ATTRIBUTE,
  type MarginRegistration,
  useRegisterMarginSlot,
} from "../margin-slot";
import { NoTooltips, PAGE_WORDS } from "../NoTooltips";
import { PAGE_SURFACE_LOOKS } from "../page-looks";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import type { SlotProps } from "../slot-props";
import { usableControl } from "../usable-control";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";

/** The key `l`'s name in the list of keys. */
const LABELS_CONTROL_NAME = "Edit labels";

/**
 * Details' properties: the one panel `IssueMarginPanel` draws, filled into the shell's Details
 * drawer.
 *
 * The panel is drawn once for the life of the page into its own stage, an element this slot
 * holds, and the stage is appended to the host the neutral margin body draws. So the
 * panel keeps one React parent while Details closes and opens, and nothing in it - an open
 * editor, a list the reader opened - is thrown away. The drawer's own cards, the threads of an
 * open document and its composer, stand above the sections only while a document's editor is
 * on the page (`useMargin().documentBridge`, which `ProofDocument.tsx` sets): the panel holds no
 * list of the conversation, which is the outline.
 *
 * Slots share no state, so this slot keeps which of the two editors of its rows is open and
 * makes its own set of the issue's writes; the header's writes reach the same keyed line of the
 * issue (`useIssueHeaderWrites.ts`). It binds `l`, which opens Details at the Labels row with
 * the labels' control pressed.
 */
export function DetailsSlot({ issue }: SlotProps): ReactNode {
  const state = useQuery(userStateQuery()).data;
  const writes = useIssueHeaderWrites(issue, stateForIssue(state, issue.key));
  // The one editor open in a row of Details - the parent's or the route's - which the rows'
  // own controls and the add menu open.
  const [editingField, setEditingField] = useState<IssueField | null>(null);
  // The panel's stage, one for the life of the page (above): state and not a memo, since React
  // may throw a memo's value away, and a second stage would draw the panel again and close an
  // open editor.
  const [stage] = useState(() => {
    const element = document.createElement("div");
    // No box of its own: the panel is a child of the host that holds it.
    element.className = "contents";
    return element;
  });
  // The drawer's `aside` the stage sits in, where a control elsewhere on the page asks for a row
  // of the panel and which Add watches (`IssueMarginPanel`): read as the host takes the stage,
  // since the panel is drawn before any host holds it.
  const [drawerBox, setDrawerBox] = useState<HTMLElement | null>(null);
  // Every attachment has its own identity, even when two attachments use the same host.
  const attachment = useRef<object | undefined>(undefined);
  const holdPanel = useCallback(
    (host: HTMLElement) => {
      const entry = {};
      attachment.current = entry;
      host.append(stage);
      setDrawerBox(host.closest<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`));
      return () => {
        if (attachment.current !== entry) return;
        attachment.current = undefined;
        if (stage.parentElement === host) stage.remove();
        setDrawerBox(null);
      };
    },
    [stage]
  );
  const openDetailsAt = useOpenDetailsAt();
  useKeymap("issue", [
    {
      // The labels' control is in Details' Labels row: the key opens Details there and presses
      // it, as a reader does.
      effect: "moves the reader",
      id: "labels",
      keys: "l",
      label: LABELS_CONTROL_NAME,
      run: () => openDetailsAt("labels", true),
      when: () => {
        // The control, by the name it has for the issue as it is now (`labelsControlName`):
        // "Add a label to CORE-1" while it has no label, "Edit labels" once it has one, and
        // "Saving labels of CORE-1" while a save of them is out, which the panel's labels read
        // from these same writes. While that save is out the control is busy, `aria-disabled` and
        // refusing to open, so `l` acts only while the control takes a press (`usableControl`),
        // which counts no refusal from Details being closed: the key opens Details at the row
        // first. A closed Development is a refusal: it keeps the row on the page but `hidden`
        // (`details-leaves.tsx`'s `PropertySection`), so `l` is off while Development is closed.
        const name = labelsControlName(issue.key, {
          labels: issue.labels ?? [],
          saving: writes.labels.isPending,
          words: { ANSWER_LINES, CONTROL_LABELS },
        });
        return usableControl(
          document.querySelector(
            `[${DETAILS_ROW_ATTRIBUTE}="labels"] button[aria-label="${CSS.escape(name)}"]`
          )
        );
      },
    },
  ]);
  return (
    <>
      {createPortal(
        <NoTooltips>
          <IssueMarginPanel
            documentArtifact={primarySpec(issue)}
            drawerBox={drawerBox}
            editingField={editingField}
            isClosed={issue.closed_at !== null}
            issue={issue}
            onEditingField={setEditingField}
            state={state}
            writes={writes}
          />
        </NoTooltips>,
        stage
      )}
      <DetailsRegistration panelHost={holdPanel} />
    </>
  );
}

/**
 * The page's authoritative document visibility, separate from its panel: margin hover,
 * selection and placement changes redraw this subscriber, not the panel.
 */
function DetailsRegistration({
  panelHost,
}: {
  panelHost: MarginRegistration["panelHost"];
}): null {
  const documentUp = useMargin().documentBridge !== undefined;
  const registration = useMemo(
    () => ({ documentUp, looks: PAGE_SURFACE_LOOKS, panelHost, words: PAGE_WORDS }),
    [documentUp, panelHost]
  );
  useRegisterMarginSlot(registration);
  return null;
}
