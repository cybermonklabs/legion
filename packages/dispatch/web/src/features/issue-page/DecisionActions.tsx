import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useContext,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { api } from "../../api/client";
import type { Artifact, DecisionEntry, DisplayTree } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { focusGoesTo } from "../../components/press-focus";
import { useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import {
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pagePaperBg,
  pageWordsText,
  textMutedOnCanvas,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import {
  anchorBlock,
  anchorQuote,
  applyDecisionKeep,
  changeSubject,
  changeWordsOf,
  changeWrite,
  decisionBlockId,
} from "../decision-card/change-anchor";
import { DECISION_ACT_WORDS } from "../decision-card/decision-card-words";
import {
  fieldAfterChangeError,
  useChangeField,
  useChangeSend,
  writeKeptWords,
} from "../decision-card/useChangeSend";
import { decisionLabelReads } from "../decision-card/useDecisionWrites";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { useDecisionHeadingWords } from "../issue/decision-heading";
import { usePlainHeadline } from "../refs/plain-text";
import { EVENT_FRESH } from "../refs/reference-target";
import { EMPTY_CUT } from "../refs/task-comments";
import { documentSourceOf, type TextSource } from "../refs/text-references";
import { SendInterruptedError, SendStoppedError } from "../writes/keyed-write";
import { refusedRetryNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { DISCARD_LABEL } from "../writes/write-words";
import { useNoteOwnAct } from "./own-act";
import { authorText, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";

export type RowAction = "change" | "keep";

const ROW_ACTION_ATTRIBUTE = "data-row-action";

export const ROW_ACTION_MARKS: Readonly<Record<RowAction, Readonly<Record<string, RowAction>>>> = {
  change: { [ROW_ACTION_ATTRIBUTE]: "change" },
  keep: { [ROW_ACTION_ATTRIBUTE]: "keep" },
};

export function rowActionSelector(action: RowAction): string {
  return `button[${ROW_ACTION_ATTRIBUTE}="${action}"]`;
}

const DECISION_BUTTON =
  "rounded-[7px] border-[1.5px] border-page-decision px-3 py-0.5 text-xs leading-5 font-semibold";

const TONES = {
  main: {
    failed: dangerText,
    field: undefined,
    muted: textMutedOnCanvas,
    rule: borderDefault,
    words: textSecondaryOnCanvas,
  },
  page: {
    failed: pageFailedText,
    field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusBorder}`,
    muted: pageMutedText,
    rule: pageLineBorder,
    words: pageWordsText,
  },
} as const;

function lineButtonOf(tones: (typeof TONES)[keyof typeof TONES]): string {
  return `rounded border px-1 text-xs ${tones.rule} ${tones.muted}`;
}

function keepFocusOnRow(control: HTMLElement): void {
  if (!control.contains(document.activeElement)) return;
  control.closest<HTMLElement>("[data-node-row]")?.focus({ preventScroll: true });
}

const ChangeDrafts = createContext<Map<string, string> | undefined>(undefined);

export function ChangeDraftsProvider({ children }: { children: ReactNode }): ReactNode {
  const [drafts] = useState(() => new Map<string, string>());
  return <ChangeDrafts.Provider value={drafts}>{children}</ChangeDrafts.Provider>;
}

export function DecisionActions({
  document,
  isClosed,
  nodeReference,
  tabStops = false,
}: {
  document: Artifact | undefined;
  isClosed: boolean;
  nodeReference: string | undefined;
  tabStops?: boolean;
}): ReactNode {
  const issueKey = document?.issue_key ?? "";
  const decisions = useQuery({ ...issueDecisionsQuery(issueKey, issueKey !== ""), ...EVENT_FRESH });
  const decision = (decisions.data?.entries ?? []).find((row) => row.ref === nodeReference);
  const blockId = decision === undefined ? undefined : decisionBlockId(decision);
  if (decision === undefined || blockId === undefined || document === undefined || isClosed) {
    return null;
  }
  return (
    <DecisionControls
      blockId={blockId}
      decision={decision}
      documentId={document.id}
      issueKey={issueKey}
      tabStops={tabStops}
    />
  );
}

function DecisionControls({
  blockId,
  decision,
  documentId,
  issueKey,
  tabStops,
}: {
  blockId: string;
  decision: DecisionEntry;
  documentId: string;
  issueKey: string;
  tabStops: boolean;
}): ReactNode {
  const keepButton = useRef<HTMLButtonElement>(null);
  const changeId = useId();
  const queryClient = useQueryClient();
  const noteOwnAct = useNoteOwnAct();
  const tones = TONES[useTooltips() ? "main" : "page"];
  const drafts = useContext(ChangeDrafts);
  const [changing, setChanging] = useState(() => drafts?.has(decision.ref) === true);
  const [restored, setRestored] = useState(changing);
  const field = useChangeField(drafts?.get(decision.ref) ?? "");
  const block = useMemo(() => anchorBlock(decision), [decision]);
  const quote = useMemo(() => anchorQuote(decision), [decision]);
  const source = useMemo(() => documentSourceOf(documentId, issueKey), [documentId, issueKey]);
  const { reads, words: name } = useDecisionHeadingWords(decision, source);
  const labelReads = decisionLabelReads(documentId, issueKey);
  const keep = useKeyedWrite({
    inline: true,
    issue: issueKey,
    label: () => `${CONTROL_LABELS.keep_decision} ${name}`,
    labelSource: () => ({ fallback: CONTROL_LABELS.keep_decision, reads: labelReads }),
    method: "POST",
    write: (id: string, bounds) => api.keepDecision(id, blockId, decision.text_sha256, bounds),
    onSuccess: (kept) => {
      noteOwnAct(decision.ref);
      const decisionsKey = issueDecisionsQuery(issueKey, true).queryKey;
      applyDecisionKeep(queryClient, decisionsKey, kept, decision);
    },
  });
  const send = useKeyedWrite({
    drawnFor: quote === undefined ? undefined : changeSubject(decision.ref),
    inline: true,
    issue: issueKey,
    label: () => `${CONTROL_LABELS.change_decision} ${name}`,
    labelSource: () => ({ fallback: CONTROL_LABELS.change_decision, reads: labelReads }),
    ...changeWrite(issueKey, documentId, decision.ref),
    onSuccess: () => {
      void queryClient.invalidateQueries({ exact: true, queryKey: ["comments", issueKey] });
    },
    onError: (_error, input) => {
      const words = fieldAfterChangeError(field.now(), input.body);
      drafts?.set(decision.ref, words);
      field.write(words);
      setChanging(true);
      setRestored(true);
    },
  });
  const { kept } = send;
  const keptWords = kept === undefined ? undefined : changeWordsOf(kept.body);
  const { reading, sendChange } = useChangeSend({ decision, documentId, queryClient, quote, send });
  const pending = reading || send.isPending || send.keptPending;
  const change = (open: boolean) => {
    setChanging(open);
    setRestored(false);
    field.write("");
    if (open) drafts?.set(decision.ref, "");
    else drafts?.delete(decision.ref);
    if (!open && !pending) send.reset();
  };
  const lineButton = lineButtonOf(tones);
  return (
    <>
      {reads}
      <p className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-2">
        {decision.waiting_review ? (
          <button
            className={`${DECISION_BUTTON} bg-page-decision text-page-paper`}
            {...heldPress(keep.isPending, () => {
              if (keepButton.current !== null) keepFocusOnRow(keepButton.current);
              keep.mutate(documentId);
            })}
            ref={keepButton}
            tabIndex={tabStops ? undefined : -1}
            type="button"
            {...ROW_ACTION_MARKS.keep}
            {...pageChrome}
          >
            {CONTROL_LABELS.keep_decision}
          </button>
        ) : null}
        {quote === undefined ? null : (
          <button
            aria-expanded={changing}
            className={`${DECISION_BUTTON} bg-page-paper text-page-decision`}
            id={changeId}
            onClick={() => change(!changing)}
            tabIndex={tabStops ? undefined : -1}
            type="button"
            {...ROW_ACTION_MARKS.change}
            {...pageChrome}
          >
            {CONTROL_LABELS.change_decision}
          </button>
        )}
      </p>
      {keep.error === null ? null : (
        <p className={`text-xs ${tones.failed}`} role="alert" {...pageChrome}>
          {keep.error.message}
        </p>
      )}
      {kept !== undefined ? (
        <div
          className="flex min-w-0 flex-wrap items-baseline gap-2"
          role={kept.alert ? "alert" : undefined}
        >
          <p className={`text-xs ${tones.failed}`} {...pageChrome}>
            {kept.refused !== undefined
              ? refusedRetryNote(kept.refused)
              : kept.refusal instanceof SendInterruptedError
                ? ANSWER_LINES.change_interrupted
                : ANSWER_LINES.change_not_confirmed}
          </p>
          {kept.refusal instanceof SendInterruptedError ? (
            <button
              className={lineButton}
              {...heldPress(pending, kept.retry)}
              type="button"
              {...pageChrome}
            >
              {CONTROL_LABELS.retry}
            </button>
          ) : keptWords === undefined || sendChange === undefined ? null : (
            <button
              className={lineButton}
              {...heldPress(pending, () => {
                const takeBack = changing ? writeKeptWords(field, keptWords) : undefined;
                if (takeBack !== undefined) drafts?.delete(decision.ref);
                sendChange(
                  keptWords,
                  () => {
                    if (takeBack?.()) change(false);
                  },
                  {
                    dropped: () => {
                      if (takeBack?.()) drafts?.set(decision.ref, "");
                    },
                    replacing: kept,
                  }
                );
              })}
              type="button"
              {...pageChrome}
            >
              {pending ? DECISION_ACT_WORDS.sending_change : CONTROL_LABELS.send_change}
            </button>
          )}
          <button
            data-acts-at-once=""
            className={lineButton}
            disabled={pending}
            onClick={(event) => {
              keepFocusOnRow(event.currentTarget);
              kept.discard();
            }}
            type="button"
            {...pageChrome}
          >
            {DISCARD_LABEL}
          </button>
        </div>
      ) : null}
      {changing && quote !== undefined && sendChange !== undefined ? (
        <ChangeComposer
          block={block}
          body={field.words}
          error={send.error}
          issueKey={issueKey}
          focusField={!restored}
          name={name}
          opener={changeId}
          onBody={(words) => {
            field.write(words);
            drafts?.set(decision.ref, words);
          }}
          onDone={() => change(false)}
          onSend={() => {
            drafts?.delete(decision.ref);
            sendChange(field.words, () => change(false));
          }}
          pending={pending}
          quote={quote}
          source={source}
        />
      ) : null}
    </>
  );
}

function ChangeComposer({
  block,
  body,
  error,
  focusField,
  issueKey,
  name,
  onBody,
  onDone,
  onSend,
  opener,
  pending,
  quote,
  source,
}: {
  block: DisplayTree | undefined;
  body: string;
  error: Error | null;
  focusField: boolean;
  issueKey: string;
  name: string;
  onBody: (body: string) => void;
  onDone: () => void;
  onSend: () => void;
  opener: string;
  pending: boolean;
  quote: string;
  source: TextSource | undefined;
}): ReactNode {
  const { reads: quoteReads, text: quoted } = usePlainHeadline(block, undefined, {
    taskComments: EMPTY_CUT,
    source,
    surface: "decision-change-quote",
  });
  const tones = TONES[useTooltips() ? "main" : "page"];
  const field = useRef<MentionFieldHandle | null>(null);
  useLayoutEffect(() => {
    if (focusField) field.current?.textarea()?.focus();
  }, [focusField]);
  return (
    <form
      aria-label={`${CONTROL_LABELS.change_decision} ${name}`}
      className="flex min-w-0 flex-col gap-1"
      onSubmit={(event) => {
        event.preventDefault();
        if (body.trim() === "" || pending) return;
        keepFocusOnRow(event.currentTarget);
        onSend();
      }}
      {...focusGoesTo(`#${CSS.escape(opener)}`)}
    >
      <blockquote
        className={`border-l-2 pl-2 text-xs break-words ${tones.rule} ${tones.words}`}
        data-testid="decision-quote"
        {...authorText}
      >
        {quoteReads}
        {quoted?.text ?? quote}
      </blockquote>
      <MentionField
        body={body}
        className="text-sm"
        fieldClassName={tones.field}
        fieldRef={field}
        issueKey={issueKey}
        label={CONTROL_LABELS.your_change}
        labelClassName={`block text-xs ${tones.muted}`}
        onChange={(change) => onBody(change.body)}
        onKeyDown={(event) => submitOnModifiedEnter(event)}
        rows={3}
        writing={dispatchWritingBox("decisions-change", "comment")}
      />
      {error === null ? null : (
        <p className={`text-xs ${tones.failed}`} role="alert" {...pageChrome}>
          {}
          {error instanceof SendStoppedError
            ? ANSWER_LINES.change_not_confirmed
            : ANSWER_LINES.change_not_sent}
        </p>
      )}
      <p className="flex min-w-0 flex-wrap items-baseline gap-2">
        {}
        <button
          aria-disabled={pending || undefined}
          className={lineButtonOf(tones)}
          disabled={body.trim() === ""}
          type="submit"
          {...pageChrome}
        >
          {CONTROL_LABELS.send_change}
        </button>
        <button className={lineButtonOf(tones)} onClick={onDone} type="button" {...pageChrome}>
          {CONTROL_LABELS.cancel}
        </button>
      </p>
    </form>
  );
}
