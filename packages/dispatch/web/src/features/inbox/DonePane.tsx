import type { AskRead, MyAnswerRow, OpenAskOwner } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { Icon } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type MouseEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useState,
} from "react";

import { usePageRead } from "../../api/page-error";
import { askThreadQuery, issueQuery } from "../../api/queries";
import { CappedGroup } from "../../components/CappedGroup";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { LabelPill, Pill } from "../../components/Pill";
import { RefreshFailed } from "../../components/RefreshFailed";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, linkText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { ASK_CHANGE_ANSWER_SELECTOR } from "../ask-body/AskCompletionCard";
import { AnswerResultDrawn } from "../ask-body/answer-result-drawn";
import { issuePriority } from "../issue/issue-priority";
import { MarkdownBody } from "../refs/MarkdownBody";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { ThreadHead, type ThreadHeadProps } from "../threads/ThreadHead";
import { AskCard, type AskCardHead } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import {
  DoneActLine,
  type DoneView,
  DoneViewContext,
  TokenAgent,
  throughTokenWords,
} from "./DoneControls";
import { answeredThroughApproveToken, REQUEST_CHANGES } from "./done";
import { DONE_WORDS } from "./done-words";
import { type AnsweredAsk, answeredReferenceRoute, rowType } from "./list-row";
import { PaneFrame } from "./PaneDocument";
import { PANE_FILL, usePaneScroll } from "./pane-scroll";
import { AskThreadPane, PaneCard } from "./ThreadPane";
import { ThreadRowCard } from "./ThreadRowCard";

const WORDS = DONE_WORDS.record;

const PANE_LABEL = "Selected answered ask";

const DrawnResults = createContext<ReadonlyMap<string, string>>(new Map());

function DrawnResultScope({ children }: { children: ReactNode }): ReactNode {
  const [drawn, setDrawn] = useState<ReadonlyMap<string, string>>(() => new Map());
  const report = useCallback((askId: string, at: string | null) => {
    setDrawn((was) => {
      if ((was.get(askId) ?? null) === at) return was;
      const next = new Map(was);
      if (at === null) next.delete(askId);
      else next.set(askId, at);
      return next;
    });
  }, []);
  return (
    <AnswerResultDrawn value={report}>
      <DrawnResults value={drawn}>{children}</DrawnResults>
    </AnswerResultDrawn>
  );
}

type DoneMark = NonNullable<ThreadHeadProps["mark"]>;

function answeredHead(answered: AnsweredAsk, mark: DoneMark | undefined): AskCardHead {
  const [newest] = answered.entries;
  return {
    actions: {
      dismissThread: answered.thread,
      oneQuestion: true,
      openPage: newest.ref,
    },
    issue: { ...newest.owner.issue, elementTiming: "inbox-content" },
    mark: mark === undefined ? undefined : { kind: "thread", ...mark },
  };
}

function DoneAskCard({
  answered,
  children,
  mark,
}: {
  answered: AnsweredAsk;
  children?: ReactNode;
  mark?: DoneMark;
}): ReactNode {
  const pane = usePaneScroll();
  const view = useContext(DoneViewContext);
  const thread = useQuery(askThreadQuery(answered.id));
  const read = usePageRead(askThreadQuery(answered.id).queryKey, thread);
  const issueKey = answered.entries[0].owner.issue?.key;
  const issue = useQuery({ ...issueQuery(issueKey), enabled: issueKey !== undefined });
  const changing = view?.changing?.askId === answered.id ? view.changing : undefined;
  if (issueKey !== undefined && !issue.isFetched) {
    return <LoadingSkeleton label={WORDS.loadingAsk} />;
  }
  if (read.replaced) {
    const [newest] = answered.entries;
    const kindKnown = answered.thread !== undefined || newest.ask_kind === "approval";
    return (
      <div className={pane === null ? undefined : PANE_FILL} data-answer-card={answered.id}>
        <PaneCard>
          <ThreadHead
            dismissThread={answered.thread}
            issueStatus={issue.data?.status}
            kind={kindKnown ? rowType({ answered, kind: "answered" }) : undefined}
            mark={mark}
            openPage={newest.ref}
            owner={newest.owner}
            priority={issue.data === undefined ? undefined : issuePriority(issue.data)}
            reference={answeredReferenceRoute(answered)}
          />
          <div className="px-4 pt-3 pb-4 max-md:px-3">
            <div className="mb-3">
              <MarkdownBody
                markdown={newest.question}
                source={textSourceOf("ask", answered.id, issueKey, newest.question_document)}
                surface="answers-subject"
                taskComments={WHOLE_TEXT}
                tree={newest.question_tree}
                wholeText
              />
            </div>
            <PageError
              message={[
                WORDS.askFailed,
                read.error instanceof Error ? read.error.message : "",
              ].join(" ")}
              reads={[read]}
            />
            {children}
          </div>
        </PaneCard>
      </div>
    );
  }
  if (thread.data === undefined) return <LoadingSkeleton label={WORDS.loadingAsk} />;
  const owner = answered.entries[0].owner.document;
  return (
    <div className={pane === null ? undefined : PANE_FILL} data-answer-card={answered.id}>
      <RefreshFailed className="mb-3" reads={[read]} what="this question" />
      <PressedCard
        ask={thread.data}
        changing={changing}
        head={answeredHead(answered, mark)}
        key={`${answered.id}:${changing?.press ?? 0}`}
        owner={owner}
      >
        {children}
      </PressedCard>
    </div>
  );
}

function PressedCard({
  ask,
  changing,
  children,
  head,
  owner,
}: {
  ask: AskRead;
  changing: DoneView["changing"];
  children: ReactNode;
  head: AskCardHead;
  owner: OpenAskOwner["document"];
}): ReactNode {
  const view = useContext(DoneViewContext);
  const [opens] = useState(
    () => changing !== undefined && view?.changeOwed(changing.press) === true
  );
  const press = opens ? changing?.press : undefined;
  const changeOpened = view?.changeOpened;
  const changeEnded = view?.changeEnded;
  useEffect(() => {
    if (press === undefined) return;
    changeOpened?.(press);
    return () => changeEnded?.(press);
  }, [changeEnded, changeOpened, press]);
  return (
    <AskCard
      ask={{ ...ask.ask, document: owner }}
      headFrame={AskCardHeadFrame}
      head={head}
      initialThread={ask}
      mode={opens ? "change" : "answer"}
      onChangeEnd={press === undefined ? undefined : () => changeEnded?.(press)}
      owner={owner === undefined ? undefined : { project: owner.project, slug: owner.slug }}
      takeInitialChangeFocus={opens ? changing?.takeFocus : undefined}
      variant="full"
    >
      {children}
    </AskCard>
  );
}

function answerState(entry: MyAnswerRow, replaced: boolean): string | undefined {
  if (entry.current) return WORDS.current;
  if (replaced || entry.ask_state === "answered") return DONE_WORDS.unchangeable.changed;
  return undefined;
}

function AnswerBy({ entry }: { entry: MyAnswerRow }): ReactNode {
  const token = entry.through_token;
  if (token !== undefined && answeredThroughApproveToken(entry)) {
    return (
      <>
        <TokenAgent token={token} /> {throughTokenWords(entry)}
      </>
    );
  }
  if (entry.ask_kind !== "approval") return WORDS.answered;
  return (entry.answer?.selected ?? []).includes(REQUEST_CHANGES) ? WORDS.changes : WORDS.approved;
}

function RecordEntry({ entry, replaced }: { entry: MyAnswerRow; replaced: boolean }): ReactNode {
  const view = useContext(DoneViewContext);
  const source = textSourceOf("ask", entry.ask_id, entry.owner.issue?.key, entry.question_document);
  const meta = `flex flex-wrap items-center gap-x-2 gap-y-1 text-xs ${textMutedOnCanvas}`;
  if (entry.kind === "reply" && entry.reply !== undefined) {
    const reply = entry.reply;
    const deleted = postDeletion(reply);
    return (
      <li
        className={`border-t py-2 ${borderDefault}`}
        data-answer-row={entry.ask_id}
        data-done-entry="reply"
      >
        <div className={`flex items-baseline gap-1 text-sm ${textPrimaryOnCanvas}`}>
          <span className={`shrink-0 font-medium ${textMutedOnCanvas}`}>
            {DONE_WORDS.handled.replied}
            <EditedMark at={reply.edited_at} deleted={deleted} />:
          </span>{" "}
          <PostPreview
            taskComments={WHOLE_TEXT}
            className="min-w-0 flex-1"
            deleted={deleted}
            lines={3}
            markdown={reply.body}
            source={source}
            surface="answers-reply"
            tree={reply.body_tree}
            wholeText
          />
        </div>
        <div className={meta}>
          <span>
            {WORDS.replied} <Timestamp at={entry.at} />
          </span>
        </div>
      </li>
    );
  }
  const answer = entry.answer;
  const state = answerState(entry, replaced);
  const agreed = entry.event_id !== undefined && view?.marks.byEvent.has(entry.event_id) === true;
  return (
    <li
      className={`border-t py-2 ${borderDefault}`}
      data-answer-row={entry.ask_id}
      data-done-entry="answer"
    >
      {answer === undefined ? null : (
        <div className={`text-sm ${textPrimaryOnCanvas}`}>
          {(answer.selected ?? []).length === 0 ? null : (
            <CappedGroup className="flex flex-wrap gap-2" label="options" name="options">
              {(answer.selected ?? []).map((label, index) => (
                <Pill className="max-w-full" key={label} tone="selected-label">
                  <span className="min-w-0 whitespace-normal [overflow-wrap:anywhere]">
                    <MarkdownBody
                      taskComments={WHOLE_TEXT}
                      markdown={label}
                      source={source}
                      surface="answers-chosen-options"
                      tree={answer.selected_trees?.[index]}
                      variant="inline"
                      wholeText
                    />
                  </span>
                </Pill>
              ))}
            </CappedGroup>
          )}
          {answer.text === null || answer.text === "" ? null : (
            <div className="mt-1">
              <MarkdownBody
                taskComments={WHOLE_TEXT}
                markdown={answer.text}
                source={source}
                surface="answers-answer"
                tree={answer.text_tree}
                wholeText
              />
            </div>
          )}
        </div>
      )}
      <div className={`mt-1 ${meta}`}>
        <span>
          <AnswerBy entry={entry} /> <Timestamp at={entry.at} />
        </span>
        {state === undefined ? null : state === WORDS.current ? (
          <span data-done-entry-state="current">{state}</span>
        ) : (
          <LabelPill>{state}</LabelPill>
        )}
        {agreed ? (
          <span className="flex items-center gap-1" data-done-entry-agreed="">
            <span className={linkText}>
              <Icon name="check" />
            </span>
            {WORDS.agreed}
          </span>
        ) : null}
      </div>
    </li>
  );
}

function loneAnswerAt(answered: AnsweredAsk): string | undefined {
  const [only, ...more] = answered.entries;
  if (more.length > 0 || only.kind !== "answer" || !only.current) return undefined;
  if (only.through_token !== undefined && answeredThroughApproveToken(only)) return undefined;
  return only.answer?.at;
}

function DoneRecord({ answered }: { answered: AnsweredAsk }): ReactNode {
  const drawnAt = useContext(DrawnResults).get(answered.id);
  const read = useQuery({ ...askThreadQuery(answered.id), enabled: false });
  const lone = loneAnswerAt(answered);
  const cardComing = drawnAt === undefined && read.isPending && read.isFetching;
  if (lone !== undefined && (drawnAt === lone || cardComing)) return null;
  return (
    <section aria-label={WORDS.label} className="mt-4" data-done-record={answered.id}>
      <h3 className={`text-xs font-semibold ${textMutedOnCanvas}`}>
        {WORDS.label} · {answered.entries.length}
      </h3>
      <ul className="mt-1">
        {answered.entries.map((entry, index) => (
          <RecordEntry
            entry={entry}
            key={
              entry.kind === "reply"
                ? `reply:${entry.reply?.id}`
                : `answer:${entry.event_id ?? entry.at}`
            }
            replaced={answered.entries.slice(0, index).some((later) => later.kind === "answer")}
          />
        ))}
      </ul>
    </section>
  );
}

function useKeepPlaceOnChange(answered: AnsweredAsk): (event: MouseEvent) => void {
  const view = useContext(DoneViewContext);
  return (event) => {
    const target = event.target;
    if (target instanceof Element && target.closest(ASK_CHANGE_ANSWER_SELECTOR) !== null) {
      view?.keepPlace(answered);
    }
  };
}

function DoneTail({ answered }: { answered: AnsweredAsk }): ReactNode {
  return (
    <>
      <DoneActLine answered={answered} change={false} className="mt-3" />
      <DoneRecord answered={answered} />
    </>
  );
}

export function AnsweredPane({ answered }: { answered: AnsweredAsk }): ReactNode {
  const view = useContext(DoneViewContext);
  const keepPlace = useKeepPlaceOnChange(answered);
  const after = (
    <div className="px-4 pb-4 max-md:px-3">
      <DoneTail answered={answered} />
    </div>
  );
  const thread = answered.thread === undefined ? undefined : inboxThreadRow(answered.thread);
  const changeOn = view?.changing?.askId === answered.id && view.changing.open;
  return (
    <DrawnResultScope>
      <div className="contents" onClickCapture={keepPlace}>
        {thread?.kind === "ask" && !changeOn ? (
          <AskThreadPane frame={{ after, label: PANE_LABEL }} thread={thread} />
        ) : (
          <PaneFrame after={after} label={PANE_LABEL}>
            <div className={PANE_FILL} data-inbox-pane-body="answered">
              <DoneAskCard answered={answered} />
            </div>
          </PaneFrame>
        )}
      </div>
    </DrawnResultScope>
  );
}

export function AnsweredCard({
  answered,
  children,
  mark,
}: {
  answered: AnsweredAsk;
  children?: ReactNode;
  mark?: DoneMark;
}): ReactNode {
  const view = useContext(DoneViewContext);
  const keepPlace = useKeepPlaceOnChange(answered);
  const thread = answered.thread;
  const changeOn = view?.changing?.askId === answered.id && view.changing.open;
  const record = (
    <>
      <DoneTail answered={answered} />
      {children}
    </>
  );
  return (
    <DrawnResultScope>
      <div data-done-card="" data-inbox-pane-body="answered" onClickCapture={keepPlace}>
        {thread === undefined || changeOn ? (
          <DoneAskCard answered={answered} mark={mark}>
            {record}
          </DoneAskCard>
        ) : (
          <ThreadRowCard mark={mark} thread={thread}>
            {record}
          </ThreadRowCard>
        )}
      </div>
    </DrawnResultScope>
  );
}
