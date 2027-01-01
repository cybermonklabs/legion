import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { type FormEvent, type MouseEvent, type ReactNode, type Ref, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { Link } from "react-router-dom";
import type { Actor, DisplayTree } from "../../api/types";
import { armHeldClick, refusedFor } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { PAGE_LOOKS } from "../../components/RefusableButton";
import { Dot, KindBullet } from "../../components/RowMarks";
import type { PageWords } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import {
  decisionUnsureText,
  pageFailedText,
  pageKindBullet,
  pageKindTag,
  pageWordsText,
  textMutedOnSelectedCard,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  pressClearance,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MentionField } from "../conversation/MentionField";
import { useAgentText } from "../refs/AgentName";
import type { TextExtent } from "../refs/code-ranges";
import { useMarkdownHeadline } from "../refs/markdown-engine";
import {
  type RenderedPlainHeadline,
  renderPlainHeadline,
  usePlainHeadline,
} from "../refs/plain-text";
import { blockTextScope, EMPTY_CUT } from "../refs/task-comments";
import { doubtedNote, SendInterruptedError } from "../writes/keyed-write";
import type { KeptSurfaceWrite } from "../writes/useKeyedWrite";
import { DISCARD_LABEL } from "../writes/write-words";
import { keptChangeNote } from "./change-anchor";
import {
  DECISION_ACT_WORDS,
  DECISION_KIND_WORDS,
  DECISION_LINE_WORDS,
  DECISION_LINK_WORDS,
  DECISION_STATE_WORDS,
} from "./decision-card-words";
import {
  type ChangeCancel,
  type ChangeSend,
  fieldAfterChangeError,
  useChangeCancel,
  useChangeField,
  writeKeptWords,
} from "./useChangeSend";

const TONES = {
  main: {
    failed: dangerText,
    ink: textPrimaryOnSurface,
    level: decisionUnsureText,
    link: `${linkText} ${linkHoverText}`,
    meta: textMutedOnSelectedCard,
    quote: textSecondaryOnSurface,
    reason: textSecondaryOnSurface,
  },
  page: {
    failed: pageFailedText,
    ink: pageInkText,
    level: pageQuietText,
    link: `underline ${pageInkText}`,
    meta: pageQuietText,
    quote: `${pageLineBorder} ${pageWordsText}`,
    reason: pageMutedText,
  },
} as const;

export type CardPalette = keyof typeof TONES;

const PAGE_BUTTONS = {
  primary: PAGE_LOOKS.primary,
  secondary: PAGE_LOOKS["secondary-compact"],
  "secondary-compact": PAGE_LOOKS["secondary-compact"],
} as const;

export interface CardLink {
  readonly block_id: string;
  readonly changed_since_tie: boolean;
  readonly created_at: string;
  readonly stale: boolean;
  readonly ref?: string;
  readonly text?: string;
  readonly text_tree?: DisplayTree;
}

export interface CardDecisionChange {
  readonly author: Actor;
}

export interface CardDecision {
  readonly answer?: string;
  readonly asks: readonly string[];
  readonly change?: CardDecisionChange;
  readonly changed_at: string | null;
  readonly decided_by?: Actor;
  readonly declined_by?: Actor;
  readonly heading: string;
  readonly kept_by?: Actor;
  readonly kind: "agent" | "person";
  readonly links: readonly CardLink[];
  readonly replaced: boolean;
  readonly text: string;
  readonly text_tree?: DisplayTree;
  readonly uncertainty?: string;
  readonly uncertainty_reason?: string;
  readonly unsure: boolean;
  readonly waiting_review: boolean;
  readonly whole_text?: boolean;
}

export interface DecisionText extends TextExtent {
  readonly markdown: string;
  readonly tree?: DisplayTree;
}

export type DecisionTextRenderer = (text: DecisionText) => ReactNode;

export interface CardPaths {
  readonly ask: (id: string) => string;
  readonly decision?: string;
  readonly statement: (link: Pick<CardLink, "block_id" | "ref">) => string;
}

export interface CardKeepAct {
  readonly error: Error | null;
  readonly keep: () => void;
  readonly pending: boolean;
}

export type CardKeptChange = KeptSurfaceWrite & { readonly body: string | undefined };

export interface CardChangeAct {
  readonly change: (body: string, sent: () => void, press?: ChangeSend) => void;
  readonly error: Error | null;
  readonly kept?: CardKeptChange;
  readonly pending: boolean;
  readonly quote: string;
  readonly quoteTree?: DisplayTree;
}

export interface DecisionCardProps {
  readonly authorLine: boolean;
  readonly change?: CardChangeAct;
  readonly children: ReactNode;
  readonly decision: CardDecision;
  readonly heading: string;
  readonly headingContent?: RenderedPlainHeadline;
  readonly issueKey?: string;
  readonly keep?: CardKeepAct;
  readonly marks?: Pick<PageWords, "authorText" | "pageChrome">;
  readonly palette?: CardPalette;
  readonly paths: CardPaths;
  readonly renderText: DecisionTextRenderer;
}

function levelWord(decision: CardDecision, authorLine: boolean): string | undefined {
  const level = decision.uncertainty;
  if (authorLine && level !== undefined && level !== "") return level;
  return decision.unsure || level === "high" ? DECISION_LINE_WORDS.unsure : undefined;
}

function StatementLink({
  link,
  marks,
  palette,
  to,
}: {
  link: CardLink;
  marks: DecisionCardProps["marks"];
  palette: CardPalette;
  to: string;
}): ReactNode {
  const tones = TONES[palette];
  const { reads, text } = usePlainHeadline(link.text_tree, link.text, {
    taskComments: blockTextScope(link.text_tree),
    firstLine: true,
    surface: "decision-statement-line",
  });
  const asWritten = (link.text ?? "").trim().split("\n", 1)[0]?.replace(/\s+/gu, " ").trim() ?? "";
  const line = text?.text ?? asWritten;
  return (
    <li>
      {reads}
      <Link
        className={tones.link}
        to={to}
        {...(line === "" ? marks?.pageChrome : marks?.authorText)}
      >
        {line === "" ? DECISION_LINK_WORDS.statement : renderPlainHeadline(line, text)}
      </Link>
      {link.changed_since_tie ? (
        <span className={`ml-2 text-xs ${tones.meta}`} {...marks?.pageChrome}>
          {DECISION_LINK_WORDS.changed_since}
        </span>
      ) : null}
      {link.stale ? (
        <span className={`ml-2 text-xs ${tones.meta}`} {...marks?.pageChrome}>
          {DECISION_LINK_WORDS.out_of_date}
        </span>
      ) : null}
    </li>
  );
}

export function DecisionCard({
  authorLine,
  change,
  children,
  decision,
  heading,
  headingContent,
  issueKey,
  keep,
  marks,
  palette = "main",
  paths,
  renderText,
}: DecisionCardProps): ReactNode {
  const tones = TONES[palette];
  const agentText = useAgentText(decision, authorLine);
  const level = levelWord(decision, authorLine);
  const levelMark = level === decision.uncertainty ? marks?.authorText : marks?.pageChrome;
  const reason = decision.uncertainty_reason?.trim() ?? "";
  const author = !authorLine
    ? undefined
    : decision.decided_by === undefined
      ? DECISION_LINE_WORDS.author_unknown
      : agentText.author(decision.decided_by);
  const authorMark = decision.decided_by === undefined ? marks?.pageChrome : marks?.authorText;
  const state = decision.replaced
    ? { words: DECISION_STATE_WORDS.replaced }
    : decision.declined_by !== undefined
      ? { name: agentText.author(decision.declined_by), words: DECISION_STATE_WORDS.declined_by }
      : authorLine && decision.change !== undefined
        ? { name: agentText.author(decision.change.author), words: DECISION_STATE_WORDS.changed_by }
        : decision.waiting_review
          ? { words: DECISION_STATE_WORDS.waiting_review }
          : decision.kept_by === undefined
            ? undefined
            : { name: agentText.author(decision.kept_by), words: DECISION_STATE_WORDS.kept_by };
  const text: DecisionText =
    decision.kind === "person" && decision.answer !== undefined
      ? { markdown: decision.answer, wholeText: decision.whole_text }
      : { markdown: decision.text, tree: decision.text_tree, wholeText: decision.whole_text };
  const acts = decision.waiting_review && !decision.replaced;
  const dot =
    marks === undefined ? (
      <Dot />
    ) : (
      <span className="contents" {...marks.pageChrome}>
        <Dot />
      </span>
    );
  return (
    <div className="@container/decision-card flex gap-x-2" data-decision-card="">
      <KindBullet colour={pageKindBullet.decision} mark="data-decision-bullet" />
      <div className="min-w-0 flex-1 space-y-2">
        <div className="flex flex-wrap items-start justify-start gap-x-3">
          <h3
            // biome-ignore lint/plugin/literal-style: header without a reviewed design keeps its type of 15 px on lines of 24 px (INFRA-8370 R3)
            className={`min-w-0 basis-80 grow text-[15px] leading-6 font-medium @max-[32rem]/decision-card:basis-full ${tones.ink}`}
          >
            {paths.decision === undefined ? (
              children
            ) : (
              <Link className={tones.link} to={paths.decision} {...marks?.authorText}>
                {headingContent ?? heading}
              </Link>
            )}
          </h3>
          <p
            // biome-ignore lint/plugin/literal-style: header without a reviewed design keeps its spacing (INFRA-8370 R3)
            className={`flex min-w-0 max-w-[75%] shrink-0 items-center justify-end gap-x-1.5 text-xs leading-6 whitespace-nowrap @max-[32rem]/decision-card:max-w-full @max-[32rem]/decision-card:basis-full @max-[32rem]/decision-card:flex-wrap @max-[32rem]/decision-card:justify-start ${tones.meta}`}
          >
            <span
              className={`shrink-0 font-semibold ${pageKindTag.decision}`}
              {...marks?.pageChrome}
            >
              {decision.kind === "person" ? DECISION_KIND_WORDS.person : DECISION_KIND_WORDS.agent}
            </span>
            {author === undefined ? null : (
              <>
                {dot}
                <span
                  className="min-w-0 truncate @max-[32rem]/decision-card:line-clamp-2 @max-[32rem]/decision-card:whitespace-normal @max-[32rem]/decision-card:[overflow-wrap:anywhere]"
                  {...authorMark}
                >
                  {author}
                </span>
              </>
            )}
            {decision.changed_at === null ? null : (
              <>
                {dot}
                <Timestamp at={decision.changed_at} className="shrink-0" />
              </>
            )}
          </p>
        </div>
        <div className="space-y-2" data-decision-text="">
          {renderText(text)}
        </div>
        {level === undefined && reason === "" ? null : (
          <p className="flex flex-wrap gap-x-2 text-sm" data-decision-level="">
            {level === undefined ? null : (
              <span className={`font-semibold ${tones.level}`} {...levelMark}>
                {level}
              </span>
            )}
            {reason === "" ? null : (
              <span className={tones.reason} {...marks?.authorText}>
                {reason}
              </span>
            )}
          </p>
        )}
        {decision.links.length === 0 ? null : (
          <ul className="space-y-1 text-sm" data-decision-statements="">
            {decision.links.map((link, index) => (
              <StatementLink
                // biome-ignore lint/suspicious/noArrayIndexKey: one statement can be tied twice, so the key holds the index
                key={`${link.block_id}:${index}`}
                link={link}
                marks={marks}
                palette={palette}
                to={paths.statement(link)}
              />
            ))}
          </ul>
        )}
        {decision.asks.map((ask) => (
          <Link
            className={`block text-sm ${tones.link}`}
            key={ask}
            to={paths.ask(ask)}
            {...marks?.pageChrome}
          >
            {DECISION_LINK_WORDS.the_ask}
          </Link>
        ))}
        {state === undefined ? null : (
          <p
            className={`text-xs font-semibold ${tones.meta}`}
            data-decision-state=""
            {...marks?.pageChrome}
          >
            {state.name === undefined ? (
              state.words
            ) : marks === undefined ? (
              `${state.words} ${state.name}`
            ) : (
              <>
                {`${state.words} `}
                <span {...marks.authorText}>{state.name}</span>
              </>
            )}
          </p>
        )}
        {acts && (keep !== undefined || change !== undefined) ? (
          <DecisionActs
            change={change}
            issueKey={issueKey}
            keep={keep}
            marks={marks}
            name={heading}
            palette={palette}
          />
        ) : null}
      </div>
    </div>
  );
}

interface CardButtonProps {
  readonly act?: "change" | "keep";
  readonly children: string;
  readonly expanded?: boolean;
  readonly look: keyof typeof PAGE_BUTTONS;
  readonly marks: DecisionCardProps["marks"];
  readonly onClick: (event: MouseEvent<HTMLElement>) => void;
  readonly palette: CardPalette;
  readonly pending?: boolean;
  readonly ref?: Ref<HTMLButtonElement>;
  readonly refused?: string | undefined;
  readonly type?: "button" | "submit";
}

function CardButton({
  act,
  children,
  expanded,
  look,
  marks,
  onClick,
  palette,
  pending = false,
  ref,
  refused,
  type = "button",
}: CardButtonProps): ReactNode {
  if (palette === "main") {
    const face = look === "secondary-compact" ? { variant: look } : { variant: look, wrap: true };
    return (
      <Button
        aria-expanded={expanded}
        data-decision-act={act}
        onClick={onClick}
        pending={pending}
        ref={ref}
        type={type}
        {...refusedFor(refused)}
        {...face}
        {...marks?.pageChrome}
      >
        {children}
      </Button>
    );
  }
  return (
    // biome-ignore lint/plugin/native-control: on the issue page Send change is 36 px high and grey while it cannot act, and no variant of the shared Button is
    <button
      aria-busy={pending || undefined}
      aria-disabled={pending || undefined}
      aria-expanded={expanded}
      data-decision-act={act}
      className={PAGE_BUTTONS[look]}
      disabled={!pending && refused !== undefined}
      onClick={pending ? undefined : onClick}
      onKeyDown={(event) => {
        if (event.repeat && event.key === "Enter") event.preventDefault();
      }}
      ref={ref}
      type={type}
      {...marks?.pageChrome}
    >
      {children}
    </button>
  );
}

function DecisionActs({
  change,
  issueKey,
  keep,
  marks,
  name,
  palette,
}: {
  change: CardChangeAct | undefined;
  issueKey: string | undefined;
  keep: CardKeepAct | undefined;
  marks: DecisionCardProps["marks"];
  name: string;
  palette: CardPalette;
}): ReactNode {
  const [changing, setChanging] = useState(false);
  const field = useChangeField("");
  const { stopped } = DECISION_ACT_WORDS;
  const tones = TONES[palette];
  const close = () => {
    field.write("");
    setChanging(false);
  };
  const { cancel, formLeft, opener } = useChangeCancel(close);
  const acts = useRef<HTMLDivElement>(null);
  const openBox = () => {
    flushSync(() => setChanging(true));
    acts.current?.querySelector<HTMLElement>("form textarea")?.focus();
  };
  const refused = (body: string) => {
    field.write(fieldAfterChangeError(field.now(), body));
    setChanging(true);
  };
  return (
    <div className="space-y-2" ref={acts}>
      <div className="flex gap-2">
        {keep === undefined ? null : (
          <CardButton
            act="keep"
            look="secondary-compact"
            marks={marks}
            onClick={(event) => {
              armHeldClick(event);
              keep.keep();
            }}
            palette={palette}
            pending={keep.pending}
          >
            {keep.pending ? DECISION_ACT_WORDS.keeping : DECISION_ACT_WORDS.keep}
          </CardButton>
        )}
        {change === undefined ? null : (
          <CardButton
            act="change"
            expanded={changing}
            look="secondary-compact"
            marks={marks}
            onClick={() => (changing ? close() : openBox())}
            palette={palette}
            ref={opener}
          >
            {DECISION_ACT_WORDS.change}
          </CardButton>
        )}
      </div>
      {keep === undefined || keep.error === null ? null : (
        <p className={`text-sm ${tones.failed}`} role="alert" {...marks?.pageChrome}>
          {}
          {doubtedNote(
            keep.error,
            `${stopped.keep.before}${name}${stopped.keep.after}`,
            stopped.keep_done,
            stopped.keep_anew
          ) ?? keep.error.message}
        </p>
      )}
      {}
      {change?.kept === undefined ? null : (
        <div className="flex flex-wrap items-center gap-3">
          {change.kept.refusal instanceof SendInterruptedError ? (
            <QueryError
              alert={change.kept.alert}
              message={keptChangeNote(change.kept)}
              onRetry={change.kept.retry}
              retrying={change.pending}
            />
          ) : (
            <>
              <QueryError alert={change.kept.alert} message={keptChangeNote(change.kept)} />
              {change.kept.body === undefined ? null : (
                <CardButton
                  look="primary"
                  marks={marks}
                  onClick={(event) => {
                    armHeldClick(event);
                    const kept = change.kept;
                    if (kept?.body === undefined) return;
                    const opened = !changing;
                    setChanging(true);
                    const takeBack = writeKeptWords(field, kept.body);
                    change.change(
                      kept.body,
                      () => {
                        if (takeBack?.()) setChanging(false);
                      },
                      {
                        dropped: () => {
                          if (takeBack?.() && opened) setChanging(false);
                        },
                        refused,
                        replacing: kept,
                      }
                    );
                  }}
                  palette={palette}
                  pending={change.pending}
                >
                  {change.pending
                    ? DECISION_ACT_WORDS.sending_change
                    : DECISION_ACT_WORDS.send_change}
                </CardButton>
              )}
            </>
          )}
          <CardButton
            look="secondary-compact"
            marks={marks}
            onClick={(event) => {
              armHeldClick(event);
              change.kept?.discard();
            }}
            palette={palette}
            pending={change.pending}
          >
            {DISCARD_LABEL}
          </CardButton>
        </div>
      )}
      {changing && change !== undefined ? (
        <ChangeForm
          body={field.words}
          change={change}
          issueKey={issueKey}
          marks={marks}
          name={name}
          onBody={field.write}
          onDone={cancel}
          onSend={() => change.change(field.words, close, { refused })}
          palette={palette}
          ref={formLeft}
        />
      ) : null}
    </div>
  );
}

function ChangeForm({
  body,
  change,
  issueKey,
  marks,
  name,
  onBody,
  onDone,
  onSend,
  palette,
  ref,
}: {
  body: string;
  change: CardChangeAct;
  issueKey: string | undefined;
  marks: DecisionCardProps["marks"];
  name: string;
  onBody: (body: string) => void;
  onDone: () => void;
  onSend: () => void;
  palette: CardPalette;
  ref: ChangeCancel["formLeft"];
}): ReactNode {
  const { stopped } = DECISION_ACT_WORDS;
  const tones = TONES[palette];
  const { quote, quoteTree } = change;
  const quoted = useMarkdownHeadline(quoteTree, Number.POSITIVE_INFINITY, EMPTY_CUT);
  const blank = body.trim() === "";
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (blank || change.pending) return;
    onSend();
  };
  return (
    <form
      aria-label={`${DECISION_ACT_WORDS.change} ${name}`}
      className="space-y-2"
      onSubmit={submit}
      ref={ref}
      {...marks?.authorText}
    >
      <blockquote className={`border-l-2 pl-2 text-sm ${tones.quote}`} data-testid="decision-quote">
        {quoted?.timestamps === undefined ? quote : renderPlainHeadline(quoted.text, quoted)}
      </blockquote>
      <MentionField
        body={body}
        held={change.pending}
        issueKey={issueKey}
        label={DECISION_ACT_WORDS.your_change}
        labelClassName={`block text-sm ${tones.ink}`}
        onChange={(next) => onBody(next.body)}
        onKeyDown={(event) => submitOnModifiedEnter(event)}
        start="noteThreeByTouch"
        writing={dispatchWritingBox("decisions-change", "comment")}
      />
      {change.error === null ? null : (
        <p className={`text-sm ${tones.failed}`} role="alert">
          {}
          {doubtedNote(change.error, stopped.change, stopped.change_done, stopped.change_anew) ??
            change.error.message}
        </p>
      )}
      <div className={`flex flex-wrap gap-2 ${pressClearance}`}>
        <div className="flex max-xl:any-pointer-coarse:min-h-11">
          <CardButton
            look="primary"
            marks={marks}
            onClick={armHeldClick}
            palette={palette}
            pending={change.pending}
            refused={blank && !change.pending ? DECISION_ACT_WORDS.change_blank : undefined}
            type="submit"
          >
            {change.pending ? DECISION_ACT_WORDS.sending_change : DECISION_ACT_WORDS.send_change}
          </CardButton>
        </div>
        <div className="flex max-xl:any-pointer-coarse:min-h-11">
          <CardButton look="secondary" marks={marks} onClick={onDone} palette={palette}>
            {DECISION_ACT_WORDS.cancel}
          </CardButton>
        </div>
      </div>
    </form>
  );
}
