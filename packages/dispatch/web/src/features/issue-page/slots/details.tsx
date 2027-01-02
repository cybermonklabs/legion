import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, type RefCallback, useCallback, useState } from "react";
import { createPortal } from "react-dom";

import { primarySpec } from "../../../api/issue-cache";
import { userStateQuery } from "../../../api/queries";
import { useKeymap } from "../../../hooks/keymap";
import { labelsControlName } from "../../issue/IssueLabels";
import { useMargin } from "../../margin/margin-context";
import { DETAILS_ROW_ATTRIBUTE, useOpenDetailsAt } from "../details-rows";
import type { IssueField } from "../IssueFieldForms";
import { IssueMarginCards } from "../IssueMargin";
import { DETAILS_ATTRIBUTE, useFillMarginSlot } from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import { IssuePropertyGroups } from "../sidebar/IssuePropertyGroups";
import type { SlotProps } from "../slot-props";
import { usableControl } from "../usable-control";
import { useIssueWrites } from "../useIssueHeaderWrites";

const LABELS_CONTROL_NAME = "Edit labels";

export function DetailsSlot({
  issue,
  specVersion,
}: SlotProps & { readonly specVersion?: number | undefined }): ReactNode {
  return <DetailsContents issue={issue} specVersion={specVersion} />;
}

const DetailsContents = memo(function DetailsContents({
  issue,
  specVersion,
}: Pick<SlotProps, "issue"> & { readonly specVersion: number | undefined }): ReactNode {
  const state = useQuery(userStateQuery()).data;
  const writes = useIssueWrites();
  const [editingField, setEditingField] = useState<IssueField | null>(null);
  const [stage] = useState(() => {
    const element = document.createElement("div");
    element.className = "contents";
    return element;
  });
  const [drawerBox, setDrawerBox] = useState<HTMLElement | null>(null);
  const holdPanel = useCallback(
    (host: HTMLElement | null) => {
      if (host === null) return;
      host.append(stage);
      setDrawerBox(host.closest<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`));
      return () => {
        if (stage.parentElement !== host) return;
        stage.remove();
        setDrawerBox(null);
      };
    },
    [stage]
  );
  const openDetailsAt = useOpenDetailsAt();
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "labels",
      keys: "l",
      label: LABELS_CONTROL_NAME,
      run: () => openDetailsAt("labels", true),
      when: () => {
        const name = labelsControlName(issue.key, {
          labels: issue.labels ?? [],
          saving: writes.labels.isPending,
          words: { ANSWER_LINES, CONTROL_LABELS },
        });
        const control = document.querySelector<HTMLButtonElement>(
          `[${DETAILS_ROW_ATTRIBUTE}="labels"] button[aria-label="${CSS.escape(name)}"]`
        );
        if (usableControl(control)) return true;
        return (
          control?.closest(`aside[${DETAILS_ATTRIBUTE}] dl[hidden]`) != null &&
          !control.disabled &&
          !control.matches('[aria-disabled="true"]')
        );
      },
    },
  ]);
  return (
    <>
      {createPortal(
        <NoTooltips>
          <IssuePropertyGroups
            documentArtifact={primarySpec(issue)}
            drawerBox={drawerBox}
            editingField={editingField}
            isClosed={issue.closed_at !== null}
            issue={issue}
            onEditingField={setEditingField}
            specVersion={specVersion}
            state={state}
            writes={writes}
          />
        </NoTooltips>,
        stage
      )}
      <DetailsFill holdPanel={holdPanel} />
    </>
  );
});

function DetailsFill({ holdPanel }: { holdPanel: RefCallback<HTMLElement> }): null {
  const documentUp = useMargin().documentBridge !== undefined;
  const fill = useCallback(
    (conversation: ReactNode, recoveredReply: boolean) => (
      <IssueMarginCards panelHost={holdPanel}>
        {documentUp || recoveredReply ? conversation : undefined}
      </IssueMarginCards>
    ),
    [documentUp, holdPanel]
  );
  useFillMarginSlot(fill);
  return null;
}
