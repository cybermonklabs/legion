import { useQuery } from "@tanstack/react-query";
import { createContext, type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { askThreadQuery } from "../../api/queries";
import type { MyReplyRow } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { placeInView } from "../doc/readers-place";
import { focusOnDocument } from "../shell/roving";
import { AskCard } from "./AskCard";
import { DismissControl } from "./DismissControl";
import { DoneRecord } from "./DoneRecord";
import type { DoneList, DoneRecord as RecordEntries } from "./done";
import { DONE_WORDS } from "./done-words";
import { PaneFrame } from "./PaneDocument";

/** What Done holds while it shows (`doneList`): each row's handled word and each ask's record,
 *  which the reading column reads for the row it opens. Undefined outside Done. */
export const DoneContext = createContext<DoneList | undefined>(undefined);

/** What an ask opened in Done is drawn from: its id, its record, whether the Inbox lists it, and
 *  its dismissed thread, whose Move to Inbox the card's head draws, or undefined. */
export interface DoneAsk {
  readonly askId: string;
  readonly inInbox: boolean;
  readonly record: RecordEntries;
  readonly thread: MyReplyRow | undefined;
}

/**
 * An ask opened in Done (the panels design, 6.5): its card in its current state, read from the
 * ask itself (`askThreadQuery`, the key the card's own thread read shares), with the one section
 * only Done draws, **Your answers and replies**, between its question and its thread
 * (`DoneRecord`, `AskCard`'s `record`). The card's head carries "In Inbox" while the Inbox lists
 * the ask, and Move to Inbox while its thread is dismissed (`thread`). The reading column draws
 * it in its frame (`DoneAskPane`); the drawer's open row draws it alone.
 *
 * Change answer on the record opens the card's change form in place (`mode="change"`), as the
 * Answered by you page opened it under its row: the read can outlast the press, so the form takes
 * the focus once, unless the reader has moved it elsewhere meanwhile. While the form is open the
 * record offers no second Change answer; once it closes - saved, cancelled or refused, which the
 * card tells this host (`onChangeClosed`) - the card is drawn as it was and the record offers
 * Change answer again. A saved answer is put first by the answers read, "current", and the old
 * one "replaced". A press on a reply of the record marks that reply in the card's thread and
 * opens the fold that holds it (`currentReplyId`), and shows it.
 */
export function DoneAskCard({
  askId,
  elementTiming,
  inInbox,
  record,
  thread,
}: DoneAsk & { elementTiming?: string }): ReactNode {
  const read = useQuery(askThreadQuery(askId));
  const [changing, setChanging] = useState<{ takeFocus: () => boolean } | null>(null);
  const [shownReply, setShownReply] = useState<string | undefined>(undefined);
  const card = useRef<HTMLDivElement>(null);
  // The reply the record names, once the card has drawn it as the current one: shown whole.
  useLayoutEffect(() => {
    if (shownReply === undefined) return;
    const reply = card.current?.querySelector<HTMLElement>('[data-reply][aria-current="true"]');
    if (reply !== null && reply !== undefined) placeInView(reply, { block: "nearest" });
  }, [shownReply]);
  const openChange = () => {
    const from = document.activeElement;
    let taken = false;
    setChanging({
      takeFocus: () => {
        const take = !taken && (focusOnDocument() || document.activeElement === from);
        taken = true;
        return take;
      },
    });
  };
  const [newest] = record;
  if (read.isPending) return <LoadingSkeleton label={DONE_WORDS.record.loadingAsk} />;
  if (read.isError) {
    return (
      <p className={`text-sm ${dangerText}`}>
        {`${DONE_WORDS.record.askFailed} ${read.error.message}`}
      </p>
    );
  }
  return (
    <div data-answer-card={askId} ref={card}>
      <AskCard
        // The ask's own read names no document: a project document's ask takes its document from
        // the record, so its head names the document as the Inbox's card does, and its "⋯"
        // copies the ask's reference under it.
        ask={
          newest.owner.document === undefined
            ? read.data.ask
            : { ...read.data.ask, document: newest.owner.document }
        }
        currentReplyId={shownReply}
        head={{
          elementTiming,
          issue: newest.owner.issue,
          issueLine: true,
          openPage: newest.ref,
          trail: (
            <>
              {inInbox ? (
                <span className={`shrink-0 text-xs ${textMutedOnCanvas}`} data-done-in-inbox="">
                  {DONE_WORDS.inInbox}
                </span>
              ) : null}
              {thread === undefined ? null : <DismissControl shown thread={thread} />}
            </>
          ),
        }}
        initialThread={read.data}
        // The change form is the card drawn afresh in change mode, as the Answered by you page
        // drew it, so the form opens seeded with the current answer.
        key={changing === null ? "answer" : "change"}
        mode={changing === null ? "answer" : "change"}
        onChangeClosed={() => setChanging(null)}
        record={
          <DoneRecord
            changing={changing !== null}
            onChange={openChange}
            onShowReply={setShownReply}
            record={record}
          />
        }
        takeInitialChangeFocus={changing?.takeFocus}
        variant="full"
      />
    </div>
  );
}

/** `DoneAskCard` in the reading column's frame, beside the list and in the phone's reading view,
 *  as an open question's card is drawn there (`ReadingPane`). */
export function DoneAskPane(ask: DoneAsk): ReactNode {
  return (
    <PaneFrame head={null}>
      <DoneAskCard {...ask} elementTiming="inbox-content" />
    </PaneFrame>
  );
}
