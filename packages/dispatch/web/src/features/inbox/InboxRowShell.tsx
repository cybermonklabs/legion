import { type MouseEvent, type ReactNode, useRef } from "react";
import type { OpenAskOwner } from "../../api/types";
import { CompactAge } from "../../components/list/age";
import { InboxRowShell } from "../../components/list/InboxRowFrame";
import { unreadDotBg } from "../../theme/classes";
import { textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { isPlainClick } from "../refs/picture-lightbox";
import { TYPE_LABELS } from "./grouping";
import {
  type InboxListRow,
  rowApprovalGate,
  rowId,
  rowLastActivityAt,
  rowType,
  rowUrgency,
} from "./list-row";
import { RowApprovalMark } from "./RowMarks";
import { PriorityAndUrgency, RowAvatar, RowKey, RowText, RowWriter, rowWriter } from "./RowParts";

export function CompactInboxRow({
  actions,
  check,
  children,
  group,
  handled,
  onRelease,
  onSelect,
  owner,
  ownerHref,
  phone,
  row,
  section,
  selected,
  showPriority,
  title,
}: {
  actions?: ReactNode;
  check: ReactNode;
  children?: ReactNode;
  group: string;
  handled?: ReactNode;
  onRelease: (() => void) | undefined;
  onSelect: (id: string, event?: Event) => void;
  owner: OpenAskOwner | null;
  ownerHref?: string | undefined;
  phone: boolean;
  row: InboxListRow;
  section: string;
  selected: boolean;
  showPriority: boolean;
  title?: ReactNode;
}): ReactNode {
  const id = rowId(row);
  const kind = rowType(row);
  const actor = rowWriter(row);
  const pointer = useRef("");
  function openLinkedRow(event: MouseEvent<HTMLDivElement>) {
    const touch = pointer.current === "touch";
    pointer.current = "";
    if ((!phone && !touch) || event.detail === 0 || !isPlainClick(event.nativeEvent)) return;
    if (!(event.target instanceof Element)) return;
    const link = event.target.closest<HTMLAnchorElement>("a[href]");
    if (
      !link ||
      !event.currentTarget.contains(link) ||
      (phone && !link.hasAttribute("data-inbox-key"))
    )
      return;
    event.preventDefault();
    onSelect(id, event.nativeEvent);
  }
  return (
    <InboxRowShell
      group={group}
      id={id}
      name={owner?.document?.name}
      onRelease={onRelease}
      onSelect={onSelect}
      section={section}
      selected={selected}
    >
      <div
        className="inbox-compact-row"
        data-inbox-compact-row={phone ? undefined : ""}
        data-inbox-phone-row={phone ? "" : undefined}
        onClickCapture={openLinkedRow}
        onPointerDownCapture={(event) => {
          pointer.current = event.pointerType;
        }}
      >
        {phone ? (
          <span
            aria-label={TYPE_LABELS[kind]}
            className="sr-only"
            data-inbox-kind={kind}
            role="img"
          />
        ) : null}
        {phone ? null : (
          <div className="inbox-compact-lead" data-inbox-row-lead="">
            <span data-inbox-row-check="">{check}</span>
            <span data-inbox-row-face="">
              <RowAvatar actor={actor} row={row} />
            </span>
          </div>
        )}
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <div
            className="flex h-5 min-w-0 items-center gap-1 text-sm"
            data-inbox-row-head=""
            data-inbox-row-line="one"
          >
            {phone ? (
              <>
                <span className="shrink-0" data-inbox-row-check="">
                  {check}
                </span>
                <RowWriter actor={actor} row={row} />
              </>
            ) : null}
            {row.kind === "thread" && row.thread.unread ? (
              <span
                aria-label="Unread"
                className={`${phone ? "sr-only" : "size-2 shrink-0 rounded-full"} ${unreadDotBg}`}
                data-inbox-row-unread=""
                role="img"
              />
            ) : null}
            <RowKey owner={owner} to={ownerHref} />
            {phone ? null : (
              <span className="inbox-compact-clip" data-inbox-shortens="one">
                <span className="min-w-0 grow basis-10 truncate" data-inbox-row-title="">
                  {title}
                </span>
              </span>
            )}
            <PriorityAndUrgency row={row} showPriority={showPriority} urgency={rowUrgency(row)} />
          </div>
          <div className={phone ? "grid grid-cols-[44px_minmax(0,1fr)] gap-x-1" : undefined}>
            <div
              className={`flex h-4 min-w-0 items-center gap-2 text-xs ${textMutedOnSurfaceMuted} ${phone ? "col-start-2" : ""}`}
              data-inbox-row-context=""
              data-inbox-row-line="two"
            >
              {handled ?? <RowApprovalMark gate={rowApprovalGate(row)} wordsOnly />}
              <span
                className={phone ? "min-w-0 flex-1" : "inbox-compact-clip"}
                data-inbox-shortens="two"
              >
                <span className="block min-w-0 grow basis-10 truncate" data-inbox-row-text="">
                  {!phone && row.kind === "thread" ? (
                    <RowWriter actor={actor} prefix row={row} />
                  ) : null}
                  <RowText row={row} />
                </span>
              </span>
              <span className="shrink-0 whitespace-nowrap" data-inbox-row-age="">
                <CompactAge at={rowLastActivityAt(row)} elementTiming="inbox-content" />
              </span>
              {actions}
            </div>
          </div>
        </div>
      </div>
      {children}
    </InboxRowShell>
  );
}
