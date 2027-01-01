import type { FocusEvent, ReactNode, RefObject } from "react";
import type { InboxListRow } from "../../features/inbox/list-row";
import { InboxOwnSendContext } from "../../features/inbox/send-form-landing";
import { InboxItemFocusContext } from "../../features/inbox/useAnswerFormFocus";
import { focusVisibleRing } from "../../theme/shell-classes";
import type { OwnSendHold } from "./own-send-landing";
import { PaneDivider } from "./PaneDivider";
import { PhoneReadingView, type ReadingItem } from "./PhoneReadingView";
import type { PaneSelection } from "./pane-selection";
import { INBOX_REPLY_BOX } from "./ReadingView";
import type { ListRow } from "./selection-place";
import type { useInboxHandOff } from "./useInboxHandOff";
import { columnTemplate, type InboxMode, type usePhoneItem } from "./useInboxLayout";

export interface ShownItem {
  readonly id: string;
  readonly row: InboxListRow | ReadingItem | undefined;
}

export function ListPaneFrame<Row extends ListRow>({
  aboveList,
  around,
  automatic,
  backLabel,
  bar,
  barItemControlsHost,
  bulkBarShown,
  columns,
  forgetPaneReturn,
  head,
  holdPane,
  label,
  listColumn,
  listWidth,
  mode,
  noteFocus,
  notices,
  overList,
  ownSend,
  paneClassName,
  paneSelection,
  phoneItem,
  phoneItemControlsHost,
  phonePage,
  pressHandlers,
  readingPane,
  regionRef,
  setListWidth,
  shown,
  subject,
  tightHead,
}: {
  // biome-ignore lint/plugin/free-element-prop: the content above the list, which the Inbox builds after its loading return
  aboveList: ReactNode;
  around: ((frame: ReactNode) => ReactNode) | undefined;
  automatic: boolean;
  backLabel: string | undefined;
  // biome-ignore lint/plugin/free-element-prop: the selection bar, which the Inbox builds from its marks after its loading return
  bar: ReactNode;
  barItemControlsHost: HTMLSpanElement | null;
  bulkBarShown: boolean;
  columns: boolean;
  forgetPaneReturn: (event: FocusEvent<HTMLDivElement>) => void;
  // biome-ignore lint/plugin/free-element-prop: the head line over the columns, which the Inbox builds from its controls
  head: ReactNode;
  holdPane: (node: HTMLDivElement | null) => void;
  label: string;
  // biome-ignore lint/plugin/free-element-prop: the list column, which the Inbox draws from its rows
  listColumn: ReactNode;
  listWidth: number;
  mode: InboxMode;
  noteFocus: ReturnType<typeof useInboxHandOff>["noteFocus"];
  // biome-ignore lint/plugin/free-element-prop: the notices under the list, which the Inbox builds after its loading return
  notices: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: what the page draws over the list, built from the handle
  overList: ReactNode | undefined;
  ownSend: Pick<OwnSendHold<Row>, "contextFor">;
  paneClassName: string | undefined;
  paneSelection: PaneSelection<Row>;
  phoneItem: ReturnType<typeof usePhoneItem>;
  phoneItemControlsHost: HTMLSpanElement | null;
  phonePage: boolean;
  pressHandlers: ReturnType<typeof useInboxHandOff>["pressHandlers"];
  // biome-ignore lint/plugin/free-element-prop: the reading pane or view, which the Inbox draws for the row it shows
  readingPane: ReactNode;
  regionRef: RefObject<HTMLElement | null>;
  setListWidth: (next: number) => void;
  shown: ShownItem | undefined;
  subject: Row | undefined;
  tightHead: boolean;
}): ReactNode {
  const readingView = mode === "reading" && shown !== undefined;
  const section = (
    <section
      {...pressHandlers}
      aria-label={label}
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
          ? { gridTemplateColumns: columnTemplate(listWidth, shown !== undefined) }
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
            {overList === undefined ? (
              listColumn
            ) : (
              <>
                {listColumn}
                {overList}
              </>
            )}
          </div>
          {shown === undefined ? null : (
            <>
              <PaneDivider onWidthChange={setListWidth} width={listWidth} />
              {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only reads where the focus has already gone, so the column needs no role of its own. */}
              <div
                className={`col-start-3 flex min-h-0 min-w-0 flex-col pb-[max(0px,calc(var(--inbox-selection-bar-top,0px)-1rem))] ${
                  tightHead
                    ? "row-span-2 row-start-2 [&_[data-inbox-pane-body]>[data-inbox-thread-body]]:pt-0 [&_[data-inbox-thread-body]_[data-inbox-thread]]:mt-0"
                    : "row-start-3"
                } ${paneClassName ?? ""}`}
                onBlur={forgetPaneReturn}
                onFocusCapture={(event) => {
                  if (
                    automatic &&
                    event.target instanceof HTMLTextAreaElement &&
                    event.target.matches(`[data-ask-answer], ${INBOX_REPLY_BOX}`)
                  ) {
                    paneSelection.select(shown.id);
                  }
                }}
                ref={holdPane}
              >
                <PhoneReadingView
                  itemControlsHost={tightHead ? barItemControlsHost : null}
                  id={shown.id}
                  row={shown.row}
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
          <div hidden={readingView}>
            {overList === undefined ? (
              listColumn
            ) : (
              <>
                {listColumn}
                {overList}
              </>
            )}
          </div>
          {readingView ? (
            <div className="inbox-phone-item" ref={phoneItem.ref}>
              <PhoneReadingView
                backLabel={backLabel}
                itemControlsHost={phoneItemControlsHost}
                onBack={paneSelection.close}
                id={shown.id}
                row={shown.row}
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
  );
  return (
    <InboxOwnSendContext value={ownSend.contextFor(subject)}>
      <InboxItemFocusContext value={true}>
        {around === undefined ? section : around(section)}
      </InboxItemFocusContext>
    </InboxOwnSendContext>
  );
}
