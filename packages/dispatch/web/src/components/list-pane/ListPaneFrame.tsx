import type { FocusEvent, ReactNode, RefObject } from "react";
import { type RowDismiss, RowDismissContext } from "../../features/inbox/DismissControl";
import { type DoneView, DoneViewContext } from "../../features/inbox/DoneControls";
import { inboxEntryState } from "../../features/inbox/entry-state";
import { type InboxListRow, rowId } from "../../features/inbox/list-row";
import type { useInboxOwnSend } from "../../features/inbox/own-send-landing";
import { RowsLeftContext } from "../../features/inbox/rows-left";
import { BulkSnoozingContext } from "../../features/inbox/SnoozeControl";
import { InboxOwnSendContext } from "../../features/inbox/send-form-landing";
import { InboxItemFocusContext } from "../../features/inbox/useAnswerFormFocus";
import type { InboxShow } from "../../features/refs/routes";
import { focusVisibleRing } from "../../theme/shell-classes";
import { FOCUS_ENDS_WITH_PRESS } from "../focus-place";
import { PaneDivider } from "./PaneDivider";
import { PhoneReadingView } from "./PhoneReadingView";
import type { PaneSelection } from "./pane-selection";
import { INBOX_REPLY_BOX } from "./ReadingView";
import type { useInboxHandOff } from "./useInboxHandOff";
import { columnTemplate, type InboxMode, type usePhoneItem } from "./useInboxLayout";

export function ListPaneFrame({
  aboveList,
  bar,
  barItemControlsHost,
  bulkBarShown,
  bulkSnoozing,
  columns,
  doneView,
  entryState,
  forgetPaneReturn,
  head,
  holdPane,
  left,
  listColumn,
  listWidth,
  mode,
  noteFocus,
  notices,
  ownSend,
  paneSelection,
  phoneItem,
  phoneItemControlsHost,
  phonePage,
  pressHandlers,
  readingPane,
  regionRef,
  rowDismiss,
  setListWidth,
  show,
  status,
  subject,
  tightHead,
}: {
  // biome-ignore lint/plugin/free-element-prop: the content above the list, which the Inbox builds after its loading return
  aboveList: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the selection bar, which the Inbox builds from its marks after its loading return
  bar: ReactNode;
  barItemControlsHost: HTMLSpanElement | null;
  bulkBarShown: boolean;
  bulkSnoozing: ReadonlySet<string>;
  columns: boolean;
  doneView: DoneView | undefined;
  entryState: unknown;
  forgetPaneReturn: (event: FocusEvent<HTMLDivElement>) => void;
  // biome-ignore lint/plugin/free-element-prop: the head line over the columns, which the Inbox builds from its controls
  head: ReactNode;
  holdPane: (node: HTMLDivElement | null) => void;
  left: ReadonlySet<string>;
  // biome-ignore lint/plugin/free-element-prop: the list column, which the Inbox draws from its rows
  listColumn: ReactNode;
  listWidth: number;
  mode: InboxMode;
  noteFocus: ReturnType<typeof useInboxHandOff>["noteFocus"];
  // biome-ignore lint/plugin/free-element-prop: the notices under the list, which the Inbox builds after its loading return
  notices: ReactNode;
  ownSend: Pick<ReturnType<typeof useInboxOwnSend>, "contextFor">;
  paneSelection: PaneSelection;
  phoneItem: ReturnType<typeof usePhoneItem>;
  phoneItemControlsHost: HTMLSpanElement | null;
  phonePage: boolean;
  pressHandlers: ReturnType<typeof useInboxHandOff>["pressHandlers"];
  // biome-ignore lint/plugin/free-element-prop: the reading pane or view, which the Inbox draws for the row it shows
  readingPane: ReactNode;
  regionRef: RefObject<HTMLElement | null>;
  rowDismiss: RowDismiss;
  setListWidth: (next: number) => void;
  show: InboxShow;
  // biome-ignore lint/plugin/free-element-prop: the selection's status line, which the Inbox builds after its loading return
  status: ReactNode;
  subject: InboxListRow | undefined;
  tightHead: boolean;
}): ReactNode {
  const readingView = mode === "reading" && subject !== undefined;
  const content = (
    // Every thread this list draws - in the column or the reading view, and in a card of the
    // drawer - draws its own Dismiss from here (`DismissControl`).
    <RowDismissContext value={rowDismiss}>
      <RowsLeftContext value={left}>
        {/* Every Snooze this list draws - a row's, and the one in the column card's head band - is held while the
          bar's own Snooze write is out over its ask (`SnoozeControl`). */}
        <DoneViewContext value={doneView}>
          <BulkSnoozingContext value={bulkSnoozing}>
            {status}
            <section
              {...pressHandlers}
              {...FOCUS_ENDS_WITH_PRESS}
              aria-label="Inbox"
              className={`focus-visible:ring-2 focus-visible:ring-inset ${focusVisibleRing} ${
                mode === "columns"
                  ? "grid min-h-0 flex-1 grid-rows-[auto_auto_minmax(0,1fr)]"
                  : readingView
                    ? `flex min-h-0 flex-1 flex-col ${phonePage && bulkBarShown ? "" : "gap-4"}`
                    : phonePage
                      ? ""
                      : "space-y-4"
              }`}
              onFocus={noteFocus}
              ref={regionRef}
              style={
                columns
                  ? { gridTemplateColumns: columnTemplate(listWidth, subject !== undefined) }
                  : undefined
              }
            >
              {/* The selection bar stays mounted in one place for its focus hand-off. On a phone
              it takes the usual 44 px slot, in flow above any notices. The wrapper keeps the
              region's spacing off the fixed bar without adding a layout box. */}
              {columns ? head : null}
              <div
                className={
                  columns
                    ? `col-span-full flex min-w-0 flex-col ${tightHead ? "row-start-1 mb-2 gap-2" : "row-start-2 mb-4 gap-4"}`
                    : "contents"
                }
              >
                <div className="contents">{bar}</div>
                <div hidden={readingView}>{aboveList}</div>
                {notices}
              </div>
              {mode === "columns" ? (
                <>
                  <div className="col-start-1 row-start-3 flex min-h-0 min-w-0 flex-col">
                    {listColumn}
                  </div>
                  {subject === undefined ? null : (
                    <>
                      <PaneDivider onWidthChange={setListWidth} width={listWidth} />
                      {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only reads where the focus has already gone, so the column needs no role of its own. */}
                      <div
                        className={`col-start-3 flex min-h-0 min-w-0 flex-col pb-[max(0px,calc(var(--inbox-selection-bar-top,0px)-1rem))] ${
                          tightHead
                            ? "row-span-2 row-start-2 [&_[data-inbox-pane-body]>[data-inbox-thread-body]]:pt-0 [&_[data-inbox-thread-body]_[data-inbox-thread]]:mt-0"
                            : "row-start-3"
                        } ${show === "done" ? "[&_[data-ask-answer-result]+time]:whitespace-nowrap" : ""}`}
                        onBlur={forgetPaneReturn}
                        onFocusCapture={(event) => {
                          if (
                            inboxEntryState(entryState).inboxDefaultPick &&
                            event.target instanceof HTMLTextAreaElement &&
                            event.target.matches(`[data-ask-answer], ${INBOX_REPLY_BOX}`)
                          ) {
                            paneSelection.select(rowId(subject));
                          }
                        }}
                        ref={holdPane}
                      >
                        <PhoneReadingView
                          itemControlsHost={tightHead ? barItemControlsHost : null}
                          row={subject}
                          selectionShown={false}
                          steps={phoneItem.steps}
                          strip={false}
                        >
                          {readingPane}
                        </PhoneReadingView>
                      </div>
                    </>
                  )}
                </>
              ) : (
                <>
                  <div hidden={readingView}>{listColumn}</div>
                  {readingView ? (
                    <div className="inbox-phone-item" ref={phoneItem.ref}>
                      <PhoneReadingView
                        itemControlsHost={phoneItemControlsHost}
                        onBack={paneSelection.close}
                        row={subject}
                        selectionShown={bulkBarShown}
                        steps={phoneItem.steps}
                        viewRef={holdPane}
                      >
                        {readingPane}
                      </PhoneReadingView>
                    </div>
                  ) : null}
                </>
              )}
            </section>
          </BulkSnoozingContext>
        </DoneViewContext>
      </RowsLeftContext>
    </RowDismissContext>
  );
  return (
    <InboxOwnSendContext value={ownSend.contextFor(subject)}>
      <InboxItemFocusContext value={true}>{content}</InboxItemFocusContext>
    </InboxOwnSendContext>
  );
}
