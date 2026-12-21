/**
 * Done's own controls (dispatch://INFRA-8121/spec, R1 to R4, and its design,
 * dispatch://INFRA-8121/artifact/done-design-md): the Done toggle in the Inbox's head, and the
 * act line an answered ask's row draws under its two lines - Agree, then Change answer or why it
 * cannot change - with the words that say who answered.
 */
import { useQueryClient } from "@tanstack/react-query";
import { createContext, type ReactNode, useContext } from "react";

import { agreementRequest } from "../../api/client";
import type { Result } from "../../api/paths";
import { myAgreementsKey } from "../../api/queries";
import type { MyAnswerRow, MyAnswerToken } from "../../api/types";
import { controlPadding } from "../../components/control-names";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import {
  linkText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { ASK_CHANGE_ANSWER_SELECTOR } from "../ask-body/AskCompletionCard";
import { AgentName } from "../refs/AgentName";
import { refusedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import {
  answeredThroughApproveToken,
  handledWord,
  newestAnswer,
  REQUEST_CHANGES,
  unchangeableReason,
} from "./done";
import { DONE_WORDS } from "./done-words";
import type { AnsweredAsk } from "./list-row";
import type { DoneMarks } from "./useInboxThreadRows";

/** The look of a control on an answered ask's act line: the quiet bordered button of the Inbox's
 *  bar, at the row's compact height. */
const ACT_CONTROL = `shrink-0 rounded-lg border text-sm font-medium ${controlPadding.compact} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

/** The marker of a row's Agree, which `a` presses on the row in hand (`Inbox.tsx`). */
export const DONE_AGREE_SELECTOR = "[data-done-agree]";
/** The marker of the drawer's card of an answered ask (`DonePane.tsx`'s `AnsweredCard`). */
const DONE_CARD_SELECTOR = "[data-done-card]";
/** The marker of a row's Change answer, which `r` presses on the row in hand (`Inbox.tsx`): the
 *  act line's, or on the drawer's card, whose act line draws none, the ask's card's own. */
export const DONE_CHANGE_SELECTOR = `[data-done-change], ${DONE_CARD_SELECTOR} ${ASK_CHANGE_ANSWER_SELECTOR}`;

/** What Done hands every answered ask it draws, through context rather than props: the row, the
 *  reading column's head and the drawer's card each draw the act line, and only the list holds
 *  what it reads. Undefined outside Done, where no answered ask is drawn. */
export interface DoneView {
  /** The reader's Agree marks on the asks the list has loaded, by the event id of the answer
   *  each endorses (`GET /api/v1/me/agreements`), and whether every read of them has answered:
   *  Agree holds its press until it knows the mark it would change. */
  readonly marks: DoneMarks;
  /** Opens the ask's card in its change form, with no page between: the row is selected and
   *  its card opens in the reading column, or in the reading view below its width. */
  readonly changeAnswer: (answered: AnsweredAsk, pressed: HTMLElement) => void;
  /** The ask whose card Change answer opened in its change form, and the press that opened it:
   *  each press opens the form anew, and the form takes the focus once (`takeFocus`). `open`
   *  holds while that change is on: from the press until the form it opened closes, or the card
   *  that drew it goes. An answered ask whose thread the reader dismissed draws its thread in
   *  place of the card while no change is open (`DonePane.tsx`). */
  readonly changing:
    | {
        readonly askId: string;
        readonly open: boolean;
        readonly press: number;
        readonly takeFocus: () => boolean;
      }
    | undefined;
  /** Whether press `press` of Change answer still owes its form: true until a card has opened
   *  the form for it, so a card drawn again for a spent press - the reader saved or cancelled,
   *  went to another row and came back - opens no form. Reads; changes nothing. */
  readonly changeOwed: (press: number) => boolean;
  /** A card opened the form press `press` owed, and its change is on. The same function on every
   *  render, so a card's effect runs once for its press. */
  readonly changeOpened: (press: number) => void;
  /** The change press `press` opened is over: its form closed, or the card that drew it went.
   *  The same function on every render. */
  readonly changeEnded: (press: number) => void;
  /** Whether the reader's own act ended the change of the answer of the ask `id` names - their
   *  Cancel, their Save that landed, or the refusal that closed it - while that act's press is
   *  live: the Inbox's one answer (`Inbox.tsx`'s `changeEndedByReader`). */
  readonly changeEndedByReader: (id: string) => boolean;
  /** Keeps the row of `answered` at the place it has, so a change of its answer saved from the
   *  ask's card moves no row (R4): what Change answer's press does, and what a press of the ask's
   *  card's own Change answer does in Done's column and card (`DonePane.tsx`). */
  readonly keepPlace: (answered: AnsweredAsk) => void;
}

export const DoneViewContext = createContext<DoneView | undefined>(undefined);

/**
 * **Done**, the one control that opens the Inbox's view of what the reader handled: a toggle,
 * pressed (`aria-pressed`) while Done shows, whose press there goes back to the Inbox. It stands
 * where the Answered by you link stood: at the end of the Inbox's header line, and on a phone at
 * the head of the Inbox options panel.
 */
export function DoneControl({ done, onPress }: { done: boolean; onPress: () => void }): ReactNode {
  return (
    <button
      aria-pressed={done}
      className={`${ACT_CONTROL} flex items-center gap-1.5 whitespace-nowrap ${done ? surfaceMutedBg : ""}`}
      data-done-control=""
      onClick={onPress}
      type="button"
    >
      <span aria-hidden="true">☑</span>
      {DONE_WORDS.name}
    </button>
  );
}

/** One Agree press: the answer it names, by its ask and its event id, set or taken off. */
interface AgreePress {
  readonly agreed: boolean;
  readonly askId: string;
  readonly eventId: number;
}

/**
 * **Agree**, the reader's mark on an answer they agree with (R3), a toggle: "Agree", and "✓
 * Agreed" while the mark stands on the answer. It marks the answer current as it is pressed,
 * by that answer's event id (`PUT /api/v1/asks/{id}/agreement`), so a change of answer leaves
 * the mark on the old one and the row draws none for the new. Pressed again, it takes the mark
 * off. While the press is out the control draws what it asked for and holds; a refusal says why
 * under the line, and the mark stands as Dispatch holds it.
 */
function AgreeControl({ answer }: { answer: MyAnswerRow & { event_id: number } }): ReactNode {
  const view = useContext(DoneViewContext);
  const queryClient = useQueryClient();
  const write = useKeyedWrite<Result<"/api/v1/asks/{id}/agreement", "put">, AgreePress>({
    inline: true,
    label: (press) => (press.agreed ? "Answer agreed" : "Agree taken off"),
    // The marks are read again before the press lets go, so the control never draws the old
    // mark between its answer and the read.
    onSuccess: () => queryClient.invalidateQueries({ queryKey: myAgreementsKey }),
    request: (press) =>
      agreementRequest(press.askId, { agreed: press.agreed, answer_event_id: press.eventId }),
    target: (press) => `agreement:${press.askId}`,
  });
  const stood = view?.marks.byEvent.get(answer.event_id)?.current === true;
  const agreed = write.isPending && write.variables !== undefined ? write.variables.agreed : stood;
  // Until the reads of the marks answer, a press could send the mark the reader already holds,
  // or take off one they cannot see: the control holds it.
  const press = heldPress(write.isPending || view?.marks.known === false, () =>
    write.mutate({ agreed: !agreed, askId: answer.ask_id, eventId: answer.event_id })
  );
  return (
    <>
      <button
        aria-disabled={press["aria-disabled"]}
        aria-pressed={agreed}
        className={`${ACT_CONTROL} flex items-center gap-1 ${agreed ? surfaceMutedBg : ""}`}
        data-done-agree={answer.event_id}
        onClick={press.onClick}
        type="button"
      >
        {agreed ? (
          <span aria-hidden="true" className={linkText}>
            ✓
          </span>
        ) : null}
        {agreed ? DONE_WORDS.agreed : DONE_WORDS.agree}
      </button>
      {write.isError ? (
        <div className="basis-full">
          <QueryError message={refusedNote("change the Agree mark", write.error)} />
        </div>
      ) : null}
    </>
  );
}

/**
 * The act line of an answered ask (R3, R4): Agree while the reader's newest answer is the ask's
 * current one, the answer Agree can mark; then Change answer where Dispatch changes that answer,
 * or, in its place, why it does not, in the Answered by you page's words. A row of an ask the
 * reader only replied on draws none. One press each: Agree marks, and Change answer opens the
 * ask's card in its change form (`DoneView.changeAnswer`). The reading column's head leaves
 * Change answer out (`change`), since the ask's card under it draws its own.
 */
export function DoneActLine({
  answered,
  change = true,
  className = "pl-6",
}: {
  answered: AnsweredAsk;
  /** Whether the line draws Change answer; the reason it cannot change is drawn either way. */
  change?: boolean;
  /** Where the line starts: the row's text indent, or the head's own edge. */
  className?: string;
}): ReactNode {
  const view = useContext(DoneViewContext);
  const answer = newestAnswer(answered.entries);
  if (answer === undefined) return null;
  const reason = unchangeableReason(answer);
  const eventId = answer.event_id;
  let changeSlot: ReactNode = null;
  if (reason !== undefined) {
    changeSlot = (
      <span className={`text-xs ${textSecondaryOnCanvas}`} data-done-unchangeable="">
        {reason}
      </span>
    );
  } else if (change) {
    changeSlot = (
      <button
        className={ACT_CONTROL}
        data-done-change={answered.id}
        onClick={(event) => view?.changeAnswer(answered, event.currentTarget)}
        type="button"
      >
        {DONE_WORDS.change}
      </button>
    );
  }
  return (
    <div className={`flex flex-wrap items-center gap-2 ${className}`} data-done-act-line="">
      {answer.current && eventId !== undefined ? (
        <AgreeControl answer={{ ...answer, event_id: eventId }} />
      ) : null}
      {changeSlot}
    </div>
  );
}

/** What an answer an agent made through an approve-scoped token of the reader's says after the
 *  agent that made it: "answered through your token", or for an approval's answer "approved" or
 *  "requested changes" through it. */
export function throughTokenWords(answer: MyAnswerRow): string {
  if (answer.ask_kind !== "approval") return DONE_WORDS.forYou.answered;
  return (answer.answer?.selected ?? []).includes(REQUEST_CHANGES)
    ? DONE_WORDS.forYou.changes
    : DONE_WORDS.forYou.approved;
}

/** The agent an approve token's answer names: the act's session, drawn as every agent is
 *  (`AgentName`), else the token's own name, else "An agent". */
export function TokenAgent({ token }: { token: MyAnswerToken }): ReactNode {
  if (token.session === undefined || token.session === "") {
    return token.token_name ?? DONE_WORDS.anAgent;
  }
  return (
    <AgentName inline kind="static" sessionId={token.session} storedTitle={token.token_name} />
  );
}

/**
 * How an answered ask got to Done, in words: the reader's handled word ("Answered", "Approved",
 * "Answer changed", "Changes requested", "Replied", "Dismissed"), or, where its newest answer was
 * made by an agent through a personal token of the reader's that holds `approve` (R2), that
 * agent (`TokenAgent`) and "answered through your token".
 */
export function DoneActWords({ answered }: { answered: AnsweredAsk }): ReactNode {
  const answer = newestAnswer(answered.entries);
  const token = answer?.through_token;
  if (answer === undefined || token === undefined || !answeredThroughApproveToken(answer)) {
    return (
      <span className={`shrink-0 text-sm ${textSecondaryOnCanvas}`} data-done-handled="">
        {handledWord(answered)}
      </span>
    );
  }
  return (
    <span
      className={`flex min-w-0 shrink items-baseline gap-1 text-sm ${textSecondaryOnCanvas}`}
      data-done-handled=""
      data-done-token=""
    >
      <span className="min-w-0 truncate">
        <TokenAgent token={token} />
      </span>
      <span className="shrink-0">{throughTokenWords(answer)}</span>
    </span>
  );
}
