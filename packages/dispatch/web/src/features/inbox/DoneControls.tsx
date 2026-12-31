import { Button, Icon } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";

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
import { refusedNote, useDrawn, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/write-store";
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

export const DONE_AGREE_SELECTOR = "[data-done-agree]";
const DONE_CARD_SELECTOR = "[data-done-card]";
export const DONE_CHANGE_SELECTOR = `[data-done-change], ${DONE_CARD_SELECTOR} ${ASK_CHANGE_ANSWER_SELECTOR}`;

export interface DoneView {
  readonly marks: DoneMarks;
  readonly changeAnswer: (answered: AnsweredAsk, pressed: HTMLElement) => void;
  readonly changing:
    | {
        readonly askId: string;
        readonly open: boolean;
        readonly press: number;
        readonly takeFocus: () => boolean;
      }
    | undefined;
  readonly changeOwed: (press: number) => boolean;
  readonly changeOpened: (press: number) => void;
  readonly changeEnded: (press: number) => void;
  readonly keepPlace: (answered: AnsweredAsk) => void;
}

export const DoneViewContext = createContext<DoneView | undefined>(undefined);

export function useDoneView(
  done: boolean,
  state: Pick<DoneView, "changeEnded" | "changeOpened" | "changeOwed" | "changing" | "marks">,
  presses: Pick<DoneView, "changeAnswer" | "keepPlace">
): DoneView | undefined {
  const latest = useRef(presses);
  useLayoutEffect(() => {
    latest.current = presses;
  });
  const { changeEnded, changeOpened, changeOwed, changing, marks } = state;
  return useMemo<DoneView | undefined>(
    () =>
      done
        ? {
            changeAnswer: (answered, pressed) => latest.current.changeAnswer(answered, pressed),
            changeEnded,
            changeOpened,
            changeOwed,
            changing,
            keepPlace: (answered) => latest.current.keepPlace(answered),
            marks,
          }
        : undefined,
    [changeEnded, changeOpened, changeOwed, changing, done, marks]
  );
}

export function DoneControl({ done, onPress }: { done: boolean; onPress: () => void }): ReactNode {
  return (
    <button
      aria-pressed={done}
      className={`shrink-0 rounded-lg text-sm font-medium ${controlPadding.compact} ${secondaryButtonText} flex items-center gap-2 whitespace-nowrap ${done ? surfaceMutedBg : ""}`}
      data-done-control=""
      onClick={onPress}
      type="button"
    >
      <Icon name="check-box" />
      {DONE_WORDS.name}
    </button>
  );
}

interface AgreePress {
  readonly agreed: boolean;
  readonly askId: string;
  readonly eventId: number;
}

const agreeTarget = (askId: string) => `agreement:${askId}`;

function useClaimedRefusal(
  owns: (key: string) => boolean,
  standing: "here" | "left" | "saved"
): (how: "settle" | "unclaim") => void {
  const writes = useWrites();
  const end = useCallback(
    (how: "settle" | "unclaim"): void => {
      for (const row of writes.rows()) {
        if (row.status === "refused" && row.claimed && owns(row.pressedKey)) writes[how](row.id);
      }
    },
    [owns, writes]
  );
  useLayoutEffect(() => {
    if (standing === "left") end("unclaim");
    if (standing === "saved") end("settle");
  }, [end, standing]);
  useLayoutEffect(() => () => end("unclaim"), [end]);
  return end;
}

function AgreeControl({
  answer,
}: {
  answer: MyAnswerRow & { answer_event_id: number };
}): ReactNode {
  const view = useContext(DoneViewContext);
  const queryClient = useQueryClient();
  const writes = useWrites();
  const drawn = useDrawn(true);
  const write = useKeyedWrite<Result<"/api/v1/asks/{id}/agreement", "put">, AgreePress>({
    inline: () => drawn.current === true && "claim",
    label: (press) => (press.agreed ? "Answer agreed" : "Agree taken off"),
    onSuccess: (_saved, press) => {
      for (const row of writes.rows()) {
        if (row.target === agreeTarget(press.askId)) writes.supersede(row.id);
      }
      return queryClient.invalidateQueries({ queryKey: myAgreementsKey });
    },
    request: (press) =>
      agreementRequest(press.askId, { agreed: press.agreed, answer_event_id: press.eventId }),
    target: (press) => agreeTarget(press.askId),
  });
  const stood = view?.marks.byEvent.get(answer.answer_event_id)?.current === true;
  const pressedHere = (sent: AgreePress) => sent.eventId === answer.answer_event_id;
  const standingOf = (sent: AgreePress) => {
    if (!pressedHere(sent)) return "left";
    if (view?.marks.known !== true) return "here";
    const saved = sent.agreed ? stood : !view.marks.byEvent.has(sent.eventId);
    return saved ? "saved" : "here";
  };
  const endClaim = useClaimedRefusal(
    write.owns,
    write.isError && write.variables !== undefined ? standingOf(write.variables) : "here"
  );
  const refused = useRefusalOfSubject(write, (sent) => standingOf(sent) === "here");
  const out = write.isPending ? write.variables : undefined;
  const agreed = out !== undefined && pressedHere(out) ? out.agreed : stood;
  const earlierOut = out !== undefined && !pressedHere(out);
  const waitingId = useId();
  const press = heldPress(write.isPending || view?.marks.known === false, () => {
    endClaim("settle");
    write.mutate({ agreed: !agreed, askId: answer.ask_id, eventId: answer.answer_event_id });
  });
  return (
    <>
      <button
        aria-describedby={earlierOut ? waitingId : undefined}
        aria-disabled={press["aria-disabled"]}
        aria-pressed={agreed}
        className={`relative flex h-9 shrink-0 items-center gap-1 rounded-md border px-3 text-sm font-medium xl:any-pointer-coarse:before:absolute xl:any-pointer-coarse:before:inset-x-0 xl:any-pointer-coarse:before:-inset-y-2.25 md:h-7 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${agreed ? surfaceMutedBg : ""}`}
        data-done-agree={answer.answer_event_id}
        onClick={press.onClick}
        type="button"
      >
        {agreed ? (
          <span className={linkText}>
            <Icon name="check" />
          </span>
        ) : null}
        {agreed ? DONE_WORDS.agreed : DONE_WORDS.agree}
      </button>
      {earlierOut ? (
        <span className={`text-xs ${textSecondaryOnCanvas}`} id={waitingId}>
          {DONE_WORDS.agreeWaiting}
        </span>
      ) : null}
      {refused ? (
        <div className="basis-full">
          <QueryError message={refusedNote("change the Agree mark", write.error)} />
        </div>
      ) : null}
    </>
  );
}

export function DoneActLine({
  answered,
  change = true,
  className = "pl-6",
}: {
  answered: AnsweredAsk;
  change?: boolean;
  className?: string;
}): ReactNode {
  const view = useContext(DoneViewContext);
  const answer = newestAnswer(answered.entries);
  if (answer === undefined) return null;
  const reason = unchangeableReason(answer);
  const eventId = answer.answer_event_id;
  let changeSlot: ReactNode = null;
  if (reason !== undefined) {
    changeSlot = (
      <span className={`text-xs ${textSecondaryOnCanvas}`} data-done-unchangeable="">
        {reason}
      </span>
    );
  } else if (change) {
    changeSlot = (
      <Button
        data-done-change={answered.id}
        onClick={(event) => view?.changeAnswer(answered, event.currentTarget)}
      >
        {DONE_WORDS.change}
      </Button>
    );
  }
  return (
    <div
      className={`flex flex-wrap items-center gap-2 xl:any-pointer-coarse:min-h-11 ${className}`}
      data-done-act-line=""
    >
      {answer.current && eventId !== undefined ? (
        <AgreeControl answer={{ ...answer, answer_event_id: eventId }} key={answer.ask_id} />
      ) : null}
      {changeSlot}
    </div>
  );
}

export function throughTokenWords(answer: MyAnswerRow): string {
  if (answer.ask_kind !== "approval") return DONE_WORDS.forYou.answered;
  return (answer.answer?.selected ?? []).includes(REQUEST_CHANGES)
    ? DONE_WORDS.forYou.changes
    : DONE_WORDS.forYou.approved;
}

export function TokenAgent({ token }: { token: MyAnswerToken }): ReactNode {
  if (token.session === undefined || token.session === "") {
    return token.token_name ?? DONE_WORDS.anAgent;
  }
  return (
    <AgentName inline kind="static" sessionId={token.session} storedTitle={token.token_name} />
  );
}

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
