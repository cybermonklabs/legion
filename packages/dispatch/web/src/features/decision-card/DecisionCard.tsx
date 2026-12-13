import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/components/Button";
import {
  CardHeader,
  type CardHeaderAction,
  type CardHeaderIssue,
  type CardHeaderRichTitle,
} from "@legion/design/components/CardHeader";
import { FIELD_INPUT_CLASS } from "@legion/design/components/recipes";
import {
  type FormEvent,
  type MouseEventHandler,
  type ReactNode,
  useContext,
  useEffect,
  useState,
} from "react";
import { Link, UNSAFE_LocationContext, UNSAFE_NavigationContext } from "react-router-dom";
import type { Actor, DisplayTree } from "../../api/types";
import { personValue } from "../../components/form-adapters";
import { QueryError } from "../../components/QueryError";
import { KindBullet } from "../../components/RowMarks";
import type { PageWords } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { MentionField } from "../conversation/MentionField";
import { useAgentText } from "../refs/AgentName";
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import { usePlainHeadline } from "../refs/plain-text";
import { relativeTimeLabel } from "../refs/relative-time";
import { useRelativeTimeTick } from "../refs/Timestamp";
import { SendInterruptedError, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { type KeptSurfaceWrite, keptNote } from "../writes/useKeyedWrite";
import { DISCARD_LABEL } from "../writes/write-words";
import {
  DECISION_ACT_WORDS,
  DECISION_KIND_WORDS,
  DECISION_LINE_WORDS,
  DECISION_LINK_WORDS,
  DECISION_STATE_WORDS,
} from "./decision-card-words";
import {
  type ChangeSend,
  fieldAfterChangeError,
  useChangeField,
  writeKeptWords,
} from "./useChangeSend";

/** Every decision presentation draws the same sheet roles; page-word marks stay host data. */
const tones = {
  failed: "text-danger",
  field: FIELD_INPUT_CLASS,
  ink: "text-text",
  level: "text-attention",
  link: "text-accent hover:underline",
  meta: "text-text-muted",
  quote: "border-border text-text-muted",
  reason: "text-text-muted",
} as const;

/** One statement a decision shaped, by the tie the decision holds to it. */
export interface CardLink {
  /** The statement's block, which the caller's `paths.statement` opens. */
  readonly block_id: string;
  /** Whether the statement's text changed after the tie, as the decisions read answers it
   *  (`changed_since_tie`), ordering the two writes by their events before their times. */
  readonly changed_since_tie: boolean;
  /** When the decision was tied to the statement. */
  readonly created_at: string;
  /** Whether the decision changed after the tie. */
  readonly stale: boolean;
  /** The statement's own `dispatch://` address, by which the caller reads its words where the
   *  read of the decision holds none (`withStatementTexts`). */
  readonly ref?: string;
  /** The statement's words, whose first line is the link: the read of the decision's, else the
   *  caller's batched read of the statements' names; none, or `""`, draws the card's word for a
   *  statement it shaped (`DECISION_LINK_WORDS.statement`) as the link. */
  readonly text?: string;
  /** The server's reading of `text`, where the read that gave the words sent one. */
  readonly text_tree?: DisplayTree;
}

/** The change a person asked of the decision, which the caller found. */
export interface CardDecisionChange {
  readonly author: Actor;
}

/**
 * A decision as the card draws it: the card's own shape, so each read a caller holds
 * hands it its fields through an adapter (`adapters.ts`). Every field the card can draw that a
 * read may lack is optional, so a read that gains it hands it on with no change of the card.
 */
export interface CardDecision {
  /** A person's answer, which is a person's decision's text where the read holds it. */
  readonly answer?: string;
  /** The asks a person's decision answers, by id. */
  readonly asks: readonly string[];
  /** The change the caller found, with its author. */
  readonly change?: CardDecisionChange;
  /** When the decision last changed: its time. */
  readonly changed_at: string | null;
  /** Who made the decision, where the read says. */
  readonly decided_by?: Actor;
  /** The decision's heading: the words of its first line. */
  readonly heading: string;
  /** Who kept the decision, where a person kept it. */
  readonly kept_by?: Actor;
  readonly kind: "agent" | "person";
  /** The statements the decision shaped. */
  readonly links: readonly CardLink[];
  readonly replaced: boolean;
  /** The decision's text, its heading line included where the read writes one. */
  readonly text: string;
  /** The reading the server made of `text`, where it sent one. */
  readonly text_tree?: DisplayTree;
  /** The level of uncertainty, as the read holds it. */
  readonly uncertainty?: string;
  /** Why its maker was unsure, where the read holds it apart from the text. */
  readonly uncertainty_reason?: string;
  /** Whether its maker was unsure. */
  readonly unsure: boolean;
  readonly waiting_review: boolean;
}

/** The decision's text, or the answer a person's decision records. */
export interface DecisionText {
  readonly markdown: string;
  readonly tree?: DisplayTree;
}

/** Every presentation chooses the same stored text before rendering its ordinary content. */
export function decisionTextOf(decision: CardDecision): DecisionText {
  return decision.kind === "person" && decision.answer !== undefined
    ? { markdown: decision.answer }
    : { markdown: decision.text, tree: decision.text_tree };
}

/** Where the card's links go, which the caller knows and the decision does not. */
export interface CardPaths {
  /** The address of the ask `id`. */
  readonly ask: (id: string) => string;
  /** The decision's own place, which its heading links where the caller names one. */
  readonly decision?: string;
  /** The address that opens the statement block a link names: its block, and its own address,
   *  which names the document the block stands in. */
  readonly statement: (link: Pick<CardLink, "block_id" | "ref">) => string;
}

/** Keep, as the caller makes it. */
export interface CardKeepAct {
  readonly error: Error | null;
  readonly keep: () => void;
  readonly pending: boolean;
}

/** A Change of the decision a reload ended without Dispatch's verdict, which the card takes up
 *  from Pending changes while it is drawn (`KeyedWriteResult.kept`), with the reader's words it
 *  carried (`body`), which its Send posts again as a new comment (`ChangeSend.replacing`). `body`
 *  is `undefined` where its request holds none. */
export type CardKeptChange = KeptSurfaceWrite & { readonly body: string | undefined };

/** Change, as the caller makes it. */
export interface CardChangeAct {
  /** Sends the change `body`. `sent` runs once the write lands; `press` says what else the Send
   *  stands for and what the card is told (`ChangeSend`, `useChangeSend`). */
  readonly change: (body: string, sent: () => void, press?: ChangeSend) => void;
  readonly error: Error | null;
  /** A Change of this decision a reload kept (`CardKeptChange`); none while nothing is kept. */
  readonly kept?: CardKeptChange;
  readonly pending: boolean;
  /** The decision's words the change is anchored on, which the form quotes. */
  readonly quote: string;
}

/** The decision's heading: plain words for links, form names and writes, plus an optional
 *  foundation callback ref when an unlinked surface attaches its own rich text renderer. */
export type CardHeading =
  | { readonly words: string; readonly rootRef?: undefined }
  | CardHeaderRichTitle;

export interface DecisionCardProps {
  /** The author setting: on, the card draws the author and the level word the read holds. */
  readonly authorLine: boolean;
  /** Change, on a decision that waits for review; none where the caller writes none. */
  readonly change?: CardChangeAct;
  readonly decision: CardDecision;
  /** The decision's heading as its caller draws and words it (`CardHeading`). */
  readonly heading: CardHeading;
  /** The issue the decision is on, for the Change composer's reference picker. */
  readonly issueKey?: string;
  /** Keep, on a decision that waits for review; none where the caller writes none. */
  readonly keep?: CardKeepAct;
  /** The two marks of a host that divides its own words from an author's (`PageWords`): with
   *  them each element of the card that holds the card's own words - a label, a line, a control,
   *  the dot between two parts of a line - wears the mark of those words, which are the issue
   *  page's declared ones (`decision-card-words.ts`), and each value inside one - the author,
   *  the level the read holds and its reason, a statement's line, the name a state holds - the
   *  mark of a value, as the caller's renderer marks the heading and the text. The mark stands
   *  on each such element and never on a box that holds several: a reader of the page takes each
   *  marked element's words whole, with its values taken out, and the state and two controls in
   *  one marked box read as one word ("Waiting for review", "Keep" and "Change" as
   *  "reviewkeepchange"). The Change form's shared box and the words it quotes wear the mark of
   *  a value, and each of its actions the card's again. Dashboard hands them;
   *  no other host does, so every other surface draws the elements it always drew, with no mark. */
  readonly marks?: Pick<PageWords, "authorText" | "pageChrome">;
  readonly paths: CardPaths;
  readonly children: ReactNode;
}

/** The level word: off the setting, "Unsure" alone, for a decision its maker was unsure of or
 *  whose level is `high`; on it, the level the read holds, else "Unsure" for `unsure`. */
function levelWord(decision: CardDecision, authorLine: boolean): string | undefined {
  const level = decision.uncertainty;
  if (authorLine && level !== undefined && level !== "") return level;
  return decision.unsure || level === "high" ? DECISION_LINE_WORDS.unsure : undefined;
}

/** One statement the decision shaped, as a link by its first line, with "Changed since" and
 *  "out of date" where they apply. Its words are the link's own (`CardLink.text`), which the
 *  caller filled from one batched read of the statements' names where the decision's read holds
 *  none, which is how the server answers a tie today (`withStatementTexts`). A statement with no
 *  words - that read has not answered, failed, or names the statement gone - is still drawn, as
 *  `main`'s tab drew every link with its "out of date": as a link to the same place by the card's
 *  word for a statement it shaped (`DECISION_LINK_WORDS.statement`), and never by its block's id.
 *  A link holds no markup, so the line is the first line of the statement's text as plain words,
 *  from the reading the server made of it where the read sent one (`usePlainHeadline`): the
 *  reading list's `decision-statement-line`. The line is the statement's own words, which a host
 *  that hands `marks` gets inside the mark of a value; the card's word in their place is the
 *  card's own, inside the mark of the card's words. */
function StatementLink({
  link,
  marks,
  to,
}: {
  link: CardLink;
  marks: DecisionCardProps["marks"];
  to: string;
}): ReactNode {
  const { reads, text } = usePlainHeadline(link.text_tree, link.text, {
    firstLine: true,
    surface: "decision-statement-line",
  });
  // Until the engine has answered, the first line as written: the load state of
  // `decision-statement-line`.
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
        {line === "" ? DECISION_LINK_WORDS.statement : line}
      </Link>
      {link.changed_since_tie ? (
        <span className={`ml-2 type-meta ${tones.meta}`} {...marks?.pageChrome}>
          {DECISION_LINK_WORDS.changed_since}
        </span>
      ) : null}
      {link.stale ? (
        <span className={`ml-2 type-meta ${tones.meta}`} {...marks?.pageChrome}>
          {DECISION_LINK_WORDS.out_of_date}
        </span>
      ) : null}
    </li>
  );
}

/**
 * The host's text renderer and Change form stay in the body so neither can take a header place.
 *
 * It writes nothing of its own: Keep and Change call the acts its caller hands it, so a caller
 * hands it another write with no change of the card. It reads nothing of its own: a statement's
 * words are its caller's (`StatementLink`). It imports neither `DecisionActions` nor
 * `RowText`, and no file under `features/issue-page/`. The caller draws the frame around it.
 */
export function DecisionCard({
  authorLine,
  change,
  decision,
  heading,
  issueKey,
  keep,
  marks,
  paths,
  children,
}: DecisionCardProps): ReactNode {
  const agentText = useAgentText();
  const navigation = useContext(UNSAFE_NavigationContext);
  const location = useContext(UNSAFE_LocationContext);
  useRelativeTimeTick(decision.changed_at !== null);
  const level = levelWord(decision, authorLine);
  // The level the read holds is a value; "Unsure" is the card's own word.
  const levelMark = level === decision.uncertainty ? marks?.authorText : marks?.pageChrome;
  const reason = decision.uncertainty_reason?.trim() ?? "";
  const changedAt = decision.changed_at === null ? undefined : new Date(decision.changed_at);
  const changedValid = changedAt !== undefined && !Number.isNaN(changedAt.getTime());
  const decisionHref =
    paths.decision === undefined
      ? undefined
      : `${navigation?.basename.replace(/\/$/u, "") ?? ""}${paths.decision}`;
  const followDecision: MouseEventHandler<HTMLAnchorElement> | undefined =
    decisionHref === undefined
      ? undefined
      : (event) => {
          const anchor = event.currentTarget;
          if (
            event.defaultPrevented ||
            !isPlainClick(event.nativeEvent) ||
            !opensInThisTab(anchor) ||
            anchor.origin !== window.location.origin ||
            navigation?.navigator == null
          ) {
            return;
          }
          event.preventDefault();
          const to = { pathname: anchor.pathname, search: anchor.search, hash: anchor.hash };
          const current = location?.location;
          const same =
            current?.pathname === to.pathname &&
            current.search === to.search &&
            current.hash === to.hash;
          if (same) navigation.navigator.replace(to);
          else navigation.navigator.push(to);
        };
  const issuePlace: CardHeaderIssue =
    decisionHref !== undefined
      ? {
          kind: "item",
          title: heading.words,
          href: decisionHref,
          headingLevel: 3,
          dataAttributes: marks?.authorText,
          onNavigate: followDecision,
        }
      : heading.rootRef !== undefined
        ? {
            kind: "item",
            title: { words: heading.words, rootRef: heading.rootRef },
            headingLevel: 3,
            dataAttributes: marks?.authorText,
          }
        : {
            kind: "item",
            title: heading.words,
            headingLevel: 3,
            dataAttributes: marks?.authorText,
          };
  const state = decision.replaced
    ? { words: DECISION_STATE_WORDS.replaced }
    : authorLine && decision.change !== undefined
      ? { actor: decision.change.author, words: DECISION_STATE_WORDS.changed_by }
      : decision.waiting_review
        ? { words: DECISION_STATE_WORDS.waiting_review }
        : decision.kept_by === undefined
          ? undefined
          : { actor: decision.kept_by, words: DECISION_STATE_WORDS.kept_by };
  const acts = decision.waiting_review && !decision.replaced;
  const decisionActs = useDecisionActs({
    active: acts,
    change,
    issueKey,
    keep,
    marks,
    name: heading.words,
  });
  return (
    // The bullet hangs left of the heading, and everything under it stands at the heading's left
    // edge: an 18 px column, its 7 px dot centred on the first line.
    <div className="@container/decision-card flex gap-x-2" data-decision-card="">
      <KindBullet colour="bg-text-muted" mark="data-decision-bullet" />
      <div className="min-w-0 flex-1 space-y-2">
        <CardHeader
          issue={issuePlace}
          kind={{
            kind: "decision",
            word:
              decision.kind === "person" ? DECISION_KIND_WORDS.person : DECISION_KIND_WORDS.agent,
            dataAttributes: marks?.pageChrome,
          }}
          who={
            !authorLine
              ? undefined
              : decision.decided_by === undefined
                ? { author: { kind: "unknown", dataAttributes: marks?.pageChrome } }
                : {
                    author: {
                      ...personValue({
                        kind: decision.decided_by.kind,
                        name: agentText.author(decision.decided_by),
                      }),
                      dataAttributes: marks?.authorText,
                    },
                  }
          }
          time={
            decision.changed_at === null
              ? undefined
              : {
                  relative: changedValid
                    ? (relativeTimeLabel(changedAt, Date.now()) ?? decision.changed_at)
                    : decision.changed_at,
                  full: changedValid ? changedAt.toLocaleString() : decision.changed_at,
                  dateTime: changedValid ? decision.changed_at : undefined,
                  dataAttributes: marks?.authorText,
                }
          }
          status={{
            record:
              state === undefined
                ? undefined
                : {
                    word: state.words,
                    attribution:
                      state.actor === undefined
                        ? undefined
                        : {
                            person: {
                              ...personValue({
                                kind: state.actor.kind,
                                name: agentText.author(state.actor),
                              }),
                              dataAttributes: marks?.authorText,
                            },
                          },
                    dataAttributes: { ...marks?.pageChrome, "data-decision-state": "" },
                  },
          }}
          actions={acts ? decisionActs.actions : undefined}
        />
        <div className="space-y-2" data-decision-text="">
          {children}
        </div>
        {level === undefined && reason === "" ? null : (
          <p className="flex flex-wrap gap-x-2 type-body" data-decision-level="">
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
          <ul className="space-y-1 type-body" data-decision-statements="">
            {decision.links.map((link, index) => (
              <StatementLink
                // One statement can be tied twice, so the key holds the index.
                key={`${link.block_id}:${index}`}
                link={link}
                marks={marks}
                to={paths.statement(link)}
              />
            ))}
          </ul>
        )}
        {decision.asks.map((ask) => (
          <Link
            className={`block type-body ${tones.link}`}
            key={ask}
            to={paths.ask(ask)}
            {...marks?.pageChrome}
          >
            {DECISION_LINK_WORDS.the_ask}
          </Link>
        ))}
        {acts && (keep !== undefined || change !== undefined) ? decisionActs.content : null}
      </div>
    </div>
  );
}

function useDecisionActs({
  active,
  change,
  issueKey,
  keep,
  marks,
  name,
}: {
  active: boolean;
  change: CardChangeAct | undefined;
  issueKey: string | undefined;
  keep: CardKeepAct | undefined;
  marks: DecisionCardProps["marks"];
  /** The decision's heading as plain words, which a stopped Keep and the Change form are named
   *  after (`decision-heading-words`). */
  name: string;
}): { readonly actions: readonly CardHeaderAction[]; readonly content: ReactNode } {
  const [changing, setChanging] = useState(false);
  const field = useChangeField("");
  const { stopped } = DECISION_ACT_WORDS;
  const close = () => {
    field.write("");
    setChanging(false);
  };
  useEffect(() => {
    if (!active) {
      field.write("");
      setChanging(false);
    }
  }, [active, field.write]);
  // A Change that ends without landing opens the form, which says how it ended, with its words
  // in the field (`fieldAfterChangeError`), as well where the reader closed it while it was out.
  const refused = (body: string) => {
    field.write(fieldAfterChangeError(field.now(), body));
    setChanging(true);
  };
  return {
    actions: [
      ...(keep === undefined
        ? []
        : [
            {
              kind: "button" as const,
              id: "keep",
              label: DECISION_ACT_WORDS.keep,
              variant: "secondary" as const,
              disabled: keep.pending,
              onPress: keep.keep,
              dataAttributes: marks?.pageChrome,
            },
          ]),
      ...(change === undefined
        ? []
        : [
            {
              kind: "button" as const,
              id: "change",
              label: DECISION_ACT_WORDS.change,
              variant: "secondary" as const,
              expanded: changing,
              onPress: () => (changing ? close() : setChanging(true)),
              dataAttributes: marks?.pageChrome,
            },
          ]),
    ],
    content:
      keep?.error != null || change?.kept !== undefined || changing ? (
        <div className="space-y-2">
          {keep === undefined || keep.error === null ? null : (
            <p className={`type-body ${tones.failed}`} role="alert" {...marks?.pageChrome}>
              {/* A Keep the reader stopped may have been made, and Keep is a press of its own,
                  under a key of its own. */}
              {keep.error instanceof SendStoppedError
                ? stoppedWriteNote(
                    `${stopped.keep.before}${name}${stopped.keep.after}`,
                    stopped.keep_done,
                    { anew: stopped.keep_anew }
                  )
                : keep.error.message}
            </p>
          )}
          {/* A Change a reload kept is the decision's, whether or not its form is open. One that
              was not sent offers Retry under its own key, since nothing of it went out, held while
              any write of the decision is out; where Dispatch refused that Retry, the line says
              Dispatch's words of why (`keptNote`), and its Retry goes under a new key. One Dispatch
              has not confirmed may have been posted, so its Send is a new comment, as the form's is
              (`useChangeSend`), and the form opens to show how that send goes. Its Discard holds as
              its Send does. */}
          {change?.kept === undefined ? null : (
            <div className="flex flex-wrap items-center gap-3">
              {change.kept.refusal instanceof SendInterruptedError ? (
                <QueryError
                  alert={change.kept.alert}
                  message={keptNote(change.kept, stopped.change, stopped.change_done)}
                  onRetry={change.kept.retry}
                  retrying={change.pending}
                />
              ) : (
                <>
                  <QueryError
                    alert={change.kept.alert}
                    message={stoppedWriteNote(stopped.change, stopped.change_done, {
                      anew: stopped.change_anew,
                      stopped: change.kept.refusal,
                    })}
                  />
                  {change.kept.body === undefined ? null : (
                    <Button
                      disabled={change.pending}
                      onClick={() => {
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
                      type="button"
                      variant="primary"
                      {...marks?.pageChrome}
                    >
                      {DECISION_ACT_WORDS.send_change}
                    </Button>
                  )}
                </>
              )}
              <Button
                disabled={change.pending}
                onClick={change.kept.discard}
                type="button"
                {...marks?.pageChrome}
              >
                {DISCARD_LABEL}
              </Button>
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
              onDone={close}
              onSend={() => change.change(field.words, close, { refused })}
            />
          ) : null}
        </div>
      ) : null,
  };
}

/** The change itself: the words it is anchored on, the reader's own, and Send change. The
 *  quoted words and the shared box are not the card's, so with `marks` the form wears the mark
 *  of a value and its actions the card's own. */
function ChangeForm({
  body,
  change,
  issueKey,
  marks,
  name,
  onBody,
  onDone,
  onSend,
}: {
  /** The words in the field, which the card holds (`ChangeField`). */
  body: string;
  change: CardChangeAct;
  issueKey: string | undefined;
  marks: DecisionCardProps["marks"];
  /** The decision's heading as plain words, which names the form. */
  name: string;
  onBody: (body: string) => void;
  onDone: () => void;
  /** Sends the field's words as the decision's Change. */
  onSend: () => void;
}): ReactNode {
  const { stopped } = DECISION_ACT_WORDS;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (body.trim() === "" || change.pending) return;
    onSend();
  };
  return (
    <form
      // A form's name holds no markup: the reading list's `decision-heading-words`.
      aria-label={`${DECISION_ACT_WORDS.change} ${name}`}
      className="space-y-2"
      onSubmit={submit}
      {...marks?.authorText}
    >
      <blockquote
        className={`border-l-2 pl-2 type-body ${tones.quote}`}
        data-testid="decision-quote"
      >
        {/* The decision's own words, as they are: the reading list's `anchor-quote`. */}
        {change.quote}
      </blockquote>
      <MentionField
        body={body}
        fieldClassName={tones.field}
        issueKey={issueKey}
        label={DECISION_ACT_WORDS.your_change}
        labelClassName={`block type-body ${tones.ink}`}
        onChange={(next) => onBody(next.body)}
        onKeyDown={(event) => submitOnModifiedEnter(event)}
        rows={3}
        writing={dispatchWritingBox("decisions-change", "comment")}
      />
      {change.error === null ? null : (
        <p className={`type-body ${tones.failed}`} role="alert">
          {/* A change the reader stopped may have been posted, and Send change is a press of
              its own, under a key of its own. */}
          {change.error instanceof SendStoppedError
            ? stoppedWriteNote(stopped.change, stopped.change_done, {
                anew: stopped.change_anew,
                stopped: change.error,
              })
            : change.error.message}
        </p>
      )}
      <div className="flex gap-2">
        <Button
          disabled={change.pending || body.trim() === ""}
          type="submit"
          variant="primary"
          {...marks?.pageChrome}
        >
          {DECISION_ACT_WORDS.send_change}
        </Button>
        <Button onClick={onDone} type="button" {...marks?.pageChrome}>
          {DECISION_ACT_WORDS.cancel}
        </Button>
      </div>
    </form>
  );
}
