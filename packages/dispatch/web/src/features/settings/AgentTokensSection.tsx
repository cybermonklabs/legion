import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { api } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type {
  AgentToken,
  CreatedAgentToken,
  DispatchScope,
  DispatchTokenScope,
} from "../../api/types";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { TruncatedText } from "../../components/TruncatedText";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { compareTimestamps } from "../../lib/timestamps";
import {
  dangerHoverText,
  inlineWarningText,
  successText,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  disclosureButtonText,
  linkHoverText,
  linkText,
  primaryButtonBg,
  primaryButtonHoverBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDispatchSignIn } from "../credentials/logic/capabilities";
import { relativeTimeLabel } from "../refs/relative-time";
import { Timestamp, useRelativeTimeTick } from "../refs/Timestamp";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { refusedNote, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import {
  EditTokenDialog,
  NewTokenDialog,
  type NewTokenInput,
  tokenPrefix,
} from "./AgentTokenDialogs";
import { daysLeftLabel, expiryState, fullDate, shortDate } from "./agent-token-expiry";
import {
  heldScopes,
  MINT_SCOPES,
  MINT_SCOPES_WITHOUT_P0,
  ScopeLabels,
  WRITING_SCOPES,
  WRITING_SCOPES_WITHOUT_P0,
} from "./agent-token-scopes";
import { settingsSubmitButton } from "./classes";
import { ACT_AS_YOU, SET_P0 } from "./dispatch-scope-choices";

const agentTokensQueryKey = ["agent-tokens"] as const;

const whoAmIScopesQueryKey = ["whoami-scopes"] as const;

/**
 * How many characters of a name the table must hold whole: the Name column the table needs is as
 * wide as the widest of the tokens' names cut to this many (`TableNeed`), so every name of up to
 * 40 characters stands whole in it, and a longer one shows at least its first 40.
 */
const NAME_CHARACTERS = 40;

/**
 * The two forms of a live card's days left, each drawn by the card's own width: the cards' box
 * is their container (`@container/token-cards`), and its content box is each card's width. From
 * 22.25rem, 356 px at a 16 px default font, the card's third line holds the long form's widest,
 * "Created 12mo ago · Used 12mo ago · Expires in 7 days": 331.2 px of `text-xs` in DejaVu Sans,
 * which the pod's chromium draws for the page's `Inter`, since the pod has no Inter and Settings
 * loads no font file (measured on 2026-12-03; every age from 10 to 12 months and every day from 2
 * to 7 measures the same), beside the card's 12 px of padding a side. A narrower card, as a
 * 390 px phone's 340 px one, takes the narrow words ("in 6d"). `hidden` is `display: none`, so a
 * screen reader reads the drawn form alone. Written whole, since Tailwind generates only the
 * class strings it finds in the source.
 */
const DAYS_LEFT_FORM = {
  long: "hidden @min-[22.25rem]/token-cards:inline",
  short: "@min-[22.25rem]/token-cards:hidden",
} as const;

/** The columns of the table, Name to the actions, which the line of the empty list and of the
 *  ended tokens' toggle spans. */
const TABLE_COLUMNS = 7;

/** A mint Dispatch made and lost the answer to: the label it was pressed with, the tokens already
 *  listed under any label when it was pressed (`before`), and whether the token list has been read
 *  again since. */
interface LostMint {
  readonly label: string;
  readonly before: readonly string[];
  readonly listed: boolean;
}

/** The live tokens labelled `label` that were not listed at the press, newest first: the tokens
 *  the lost mint can be. Read by id rather than by time, since the browser's clock and the
 *  database's need not agree. */
function lostTokens(
  tokens: readonly AgentToken[] | undefined,
  { before, label }: LostMint
): AgentToken[] {
  return (tokens ?? [])
    .filter(
      (token) => token.name === label && token.revoked_at === null && !before.includes(token.id)
    )
    .sort((a, b) => compareTimestamps(b.created_at, a.created_at));
}

/** Whether `token` can still be used at `now`: neither revoked nor past its expiry. */
function isLive(token: AgentToken, now: number): boolean {
  return token.revoked_at === null && expiryState(token.expires_at, now) !== "expired";
}

/** A token's expiry in the table's Expires column: the date; from 7 days before it, the day and
 *  the days left, in the warning colour; and "Expired" past it. An ended token's is plain: a
 *  revoked token's date, or "Expired". The whole date and time is the title. */
function ExpiryCell({ live, now, token }: { live: boolean; now: number; token: AgentToken }) {
  const at = new Date(token.expires_at);
  const state = expiryState(token.expires_at, now);
  const soon = live && state === "soon";
  return (
    <time
      className={soon ? inlineWarningText : undefined}
      dateTime={token.expires_at}
      title={at.toLocaleString()}
    >
      {state === "expired"
        ? "Expired"
        : soon
          ? `${shortDate(at)} · ${daysLeftLabel(at, now)}`
          : fullDate(at)}
    </time>
  );
}

/** A relative time on a card, in its short form ("3mo ago", "10m ago"), with the instant as its
 *  title. */
function ShortTime({ at, now }: { at: string; now: number }): ReactNode {
  const date = new Date(at);
  return (
    <time className={textSecondaryOnSurface} dateTime={at} title={date.toLocaleString()}>
      {relativeTimeLabel(date, now, "short")}
    </time>
  );
}

/** The days left to `at` on a card: in full ("in 6 days") on a card with the room for them beside
 *  two ages of 12 months, and in the narrow words the ages take ("in 6d") on one without, each by
 *  the card's own width (`DAYS_LEFT_FORM`). "tomorrow" and "today" are the same words in both,
 *  and are drawn once. */
function DaysLeft({ at, now }: { at: Date; now: number }): ReactNode {
  const long = daysLeftLabel(at, now);
  const short = daysLeftLabel(at, now, "short");
  if (long === short) return long;
  return (
    <>
      <span className={DAYS_LEFT_FORM.short}>{short}</span>
      <span className={DAYS_LEFT_FORM.long}>{long}</span>
    </>
  );
}

/** A card's third line, 8 px under its second: when the token was made, last used and expires, at
 *  12 px with a middle dot between the three. A live token's expiry is its date without the year;
 *  from 7 days before it, the days left alone (`DaysLeft`), in the warning colour. An ended card
 *  names how it ended instead, "Expired" or "Revoked": a date without its year shows only on a
 *  live card, since a revoked token's date can be a year past a live one's of the same day and
 *  month. */
function CardFacts({ live, now, token }: { live: boolean; now: number; token: AgentToken }) {
  const at = new Date(token.expires_at);
  const soon = live && expiryState(token.expires_at, now) === "soon";
  const dot = <span aria-hidden="true"> · </span>;
  return (
    <p className={`mt-2 truncate text-xs ${textMutedOnSurface}`}>
      Created <ShortTime at={token.created_at} now={now} />
      {dot}
      Used{" "}
      {token.last_used_at === null ? (
        <span className={textSecondaryOnSurface}>never</span>
      ) : (
        <ShortTime at={token.last_used_at} now={now} />
      )}
      {dot}
      {live ? (
        <>
          Expires{" "}
          <time
            className={soon ? inlineWarningText : textSecondaryOnSurface}
            dateTime={token.expires_at}
            title={at.toLocaleString()}
          >
            {soon ? <DaysLeft at={at} now={now} /> : shortDate(at)}
          </time>
        </>
      ) : (
        <span className={textSecondaryOnSurface}>
          {token.revoked_at === null ? "Expired" : "Revoked"}
        </span>
      )}
    </p>
  );
}

/** The fold mark of the ended tokens' toggle: a triangle pointing right while the group is closed
 *  and down while it is open. A shape, since the page's typefaces need not hold ▸ and ▾. */
function DisclosureTriangle({ open }: { open: boolean }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className={`size-2.5 shrink-0 ${open ? "rotate-90" : ""} ${disclosureButtonText}`}
      fill="currentColor"
      viewBox="0 0 10 10"
    >
      <path d="M2 1l6 4-6 4z" />
    </svg>
  );
}

/** The closed group's toggle: "Ended tokens (N)", muted, which shows the revoked and the expired
 *  tokens below it while open. */
function EndedToggle({
  count,
  onToggle,
  open,
}: {
  count: number;
  onToggle: () => void;
  open: boolean;
}): ReactNode {
  return (
    <button
      aria-expanded={open}
      className={`flex min-h-11 items-center gap-2 text-sm ${textMutedOnSurface}`}
      onClick={onToggle}
      type="button"
    >
      <DisclosureTriangle open={open} />
      Ended tokens ({count})
    </button>
  );
}

/** What a token's row and card press: Edit opens its dialog and Revoke revokes it once the reader
 *  confirms. `revoking` holds every Revoke while a revoke is out. */
interface TokenActions {
  readonly edit: (token: AgentToken) => void;
  readonly revoke: (token: AgentToken) => void;
  readonly revoking: boolean;
}

const editButton = `text-sm font-medium ${linkText} ${linkHoverText}`;

const revokeButton = `text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${dangerText} ${dangerHoverText}`;

/** Edit and Revoke for a live token, or what stands in their place for an ended one: "Revoked",
 *  or nothing for an expired token. `size` is each button's own box: the row's 44 px line, or
 *  on a card its 4 px a side alone, where the app's touch floor (`styles.css`, below `xl`) makes
 *  each button the 44 px square a finger takes. `actions` is null in the copy that measures the
 *  table (`TableNeed`), whose buttons are drawn disabled: as wide as the row's, and taking no
 *  focus or press. */
function TokenButtons({
  actions,
  live,
  size,
  token,
}: {
  actions: TokenActions | null;
  live: boolean;
  size: string;
  token: AgentToken;
}): ReactNode {
  if (!live) {
    return token.revoked_at === null ? null : (
      <span className={`text-sm ${textMutedOnSurface}`}>Revoked</span>
    );
  }
  return (
    <>
      <button
        aria-label={`Edit ${token.name}`}
        className={`${size} ${editButton}`}
        disabled={actions === null}
        onClick={actions === null ? undefined : () => actions.edit(token)}
        type="button"
      >
        Edit
      </button>
      <button
        aria-label={`Revoke ${token.name}`}
        className={`${size} ${revokeButton}`}
        {...(actions === null
          ? { disabled: true }
          : heldPress(actions.revoking, () => actions.revoke(token)))}
        type="button"
      >
        Revoke
      </button>
    </>
  );
}

/**
 * One token's line of the table, in the columns' order: Name, cut with an ellipsis, with the
 * whole name and the prefix as its title; Token, the prefix; Scopes, the short labels on one
 * line; Created and Last used; Expires (`ExpiryCell`); and Edit and Revoke, which stay in view
 * at the line's end whatever the name. Each cell holds one line, and every column but Name keeps
 * its content's width. An ended token's line is muted. In the copy that measures the table
 * (`actions` null, `TableNeed`), Name holds the name's first `NAME_CHARACTERS` characters at
 * their own width, and Edit and Revoke are drawn disabled.
 */
function TokenRow({
  actions,
  live,
  now,
  token,
}: {
  actions: TokenActions | null;
  /** Whether the token is neither revoked nor past its expiry. */
  live: boolean;
  now: number;
  token: AgentToken;
}): ReactNode {
  return (
    <TableRow tone={live ? "default" : "muted"}>
      {actions === null ? (
        <TableCell tone={live ? "primary" : "muted"} weight="medium" wrap="nowrap">
          {/* By code points, so a name is never cut inside a character. */}
          {Array.from(token.name).slice(0, NAME_CHARACTERS).join("")}
        </TableCell>
      ) : (
        <TableCell tone={live ? "primary" : "muted"} weight="medium">
          {/* No width of its own (`w-0`) and the cell's whole width (`min-w-full`): the name gives
              the column no width, so the column takes what the others leave, and is cut there. */}
          <div className="w-0 min-w-full truncate" title={`${token.name} · ${tokenPrefix(token)}`}>
            {token.name}
          </div>
        </TableCell>
      )}
      <TableCell mono tone={live ? "secondary" : "muted"} wrap="nowrap">
        <span className="text-xs">{tokenPrefix(token)}</span>
      </TableCell>
      <TableCell wrap="nowrap">
        <ScopeLabels held={heldScopes(token.scopes)} subject={token.name} />
      </TableCell>
      <TableCell tone={live ? "secondary" : "muted"} wrap="nowrap">
        <Timestamp at={token.created_at} now={now} />
      </TableCell>
      <TableCell tone={live ? "secondary" : "muted"} wrap="nowrap">
        {token.last_used_at === null ? "Never" : <Timestamp at={token.last_used_at} now={now} />}
      </TableCell>
      <TableCell tone={live ? "secondary" : "muted"} wrap="nowrap">
        <ExpiryCell live={live} now={now} token={token} />
      </TableCell>
      <TableCell align="right" wrap="nowrap">
        {/* The buttons' 44 px are the row's: the snug row takes no padding above or below. Their
            own 4 px a side stand between the two words. */}
        <div className="flex items-center justify-end">
          <TokenButtons actions={actions} live={live} size="min-h-11 px-1" token={token} />
        </div>
      </TableCell>
    </TableRow>
  );
}

/**
 * One token's card, three lines, in this order:
 *
 * 1. The name, a button that opens the token's dialog, on one line: whole where it fits, and cut
 *    with an ellipsis only where it does not. Then Edit and Revoke (or "Revoked"), which stay on
 *    this line whatever the name. Below `xl`, where every button takes the app's 44 px touch
 *    floor (`styles.css`), a phone among those widths, each is a 44 px square and the line is
 *    44 px tall; from `xl`, at desktop width, each is its words alone, and the card keeps 12 px
 *    above the line and 8 px under it.
 * 2. The prefix, then the scopes' short labels.
 * 3. When it was made and last used, and when it expires or how it ended (`CardFacts`).
 *
 * An ended token's card is muted, and its name opens its dialog too, which holds the whole name.
 */
function TokenCard({
  actions,
  live,
  now,
  token,
}: {
  actions: TokenActions;
  /** Whether the token is neither revoked nor past its expiry. */
  live: boolean;
  now: number;
  token: AgentToken;
}): ReactNode {
  return (
    <li className={`border-b px-3 pb-3 last:border-0 xl:pt-3 ${borderDefault}`}>
      <div className="flex items-center gap-1">
        <button
          // A flex box at every width, so the name inside it is cut at the button's edge: below
          // `xl` the touch floor makes every button one (`styles.css`), and from `xl` this does.
          className={`flex min-w-0 flex-1 items-center text-left text-sm font-medium ${live ? textPrimaryOnSurface : textMutedOnSurface}`}
          onClick={() => actions.edit(token)}
          type="button"
        >
          {/* Cut, the name keeps its whole self and the prefix as its title, as a row's does. */}
          <TruncatedText title={`${token.name} · ${tokenPrefix(token)}`}>
            {token.name}
          </TruncatedText>
        </button>
        <TokenButtons actions={actions} live={live} size="px-1" token={token} />
      </div>
      <div className="flex min-w-0 items-center gap-2 xl:mt-2">
        <span className={`shrink-0 font-mono text-xs ${textSecondaryOnSurface}`}>
          {tokenPrefix(token)}
        </span>
        <ScopeLabels held={heldScopes(token.scopes)} subject={token.name} />
      </div>
      <CardFacts live={live} now={now} token={token} />
    </li>
  );
}

/** The table's head. `fill` gives Name every pixel the other columns leave, as the table drawn on
 *  the page does; the copy that measures the table (`TableNeed`) draws Name at its content's
 *  width instead. */
function TokenTableHead({ fill }: { fill: boolean }): ReactNode {
  return (
    <TableHead>
      {/* The one column with no width of its own content: it takes what the others leave. */}
      <TableHeadCell style={fill ? { width: "100%" } : undefined}>Name</TableHeadCell>
      <TableHeadCell>Token</TableHeadCell>
      <TableHeadCell>Scopes</TableHeadCell>
      <TableHeadCell>Created</TableHeadCell>
      <TableHeadCell>Last used</TableHeadCell>
      <TableHeadCell>Expires</TableHeadCell>
      <TableHeadCell>
        <span className="sr-only">Actions</span>
      </TableHeadCell>
    </TableHead>
  );
}

/**
 * A copy of the table, drawn for its width alone, which is the width the table needs for
 * `tokens` in the reader's own font: a row for every token, live and ended, whether or not the
 * ended ones are shown, each column at the width its content takes on one line (`nowrap`), the
 * actions included, and Name at the widest of the names cut to `NAME_CHARACTERS`, with the cells'
 * padding. The box `need` holds is as wide as the copy, its borders included. The copy stands in
 * a box of no height that clips it, paints nothing (`invisible`), stands outside the
 * accessibility tree (`aria-hidden`) and takes no focus or press (`inert`, its buttons
 * disabled), and it holds no id.
 */
function TableNeed({
  need,
  now,
  tokens,
}: {
  need: RefObject<HTMLDivElement | null>;
  now: number;
  tokens: readonly AgentToken[];
}): ReactNode {
  return (
    <div aria-hidden="true" className="invisible h-0 overflow-hidden" inert>
      <div className="w-max" data-token-table-need="" ref={need}>
        <TableShell label="Agent tokens" size="snug">
          <TokenTableHead fill={false} />
          <TableBody>
            {tokens.map((token) => (
              <TokenRow
                actions={null}
                key={token.id}
                live={isLive(token, now)}
                now={now}
                token={token}
              />
            ))}
          </TableBody>
        </TableShell>
      </div>
    </div>
  );
}

/** The width the table needs, read off its copy (`TableNeed`), and the token list it was read
 *  for. */
interface TableNeedRead {
  readonly tokens: readonly AgentToken[];
  readonly width: number;
}

/**
 * The list of tokens: a table where the column holds the table these tokens need, its Name
 * column at a 40-character name's width in the reader's font, and a card for each token at the
 * column's width where it does not. The live tokens stand in the list's order, then the revoked
 * and the expired ones under the closed toggle "Ended tokens (N)".
 *
 * Both widths are read in the browser, before it paints. The column's is the list's own box, as
 * wide as the section: read as the list mounts, and again by a ResizeObserver each time the box
 * resizes. The table's need is its copy's width (`TableNeed`): the copy is drawn in the commit
 * that brings a token list it has not been read for, read in that commit's layout phase, and
 * gone in the next commit, which React makes before the browser paints. So the list a reader
 * first sees is already the one that fits, and the layout changes only when the column's width
 * or the token list does: a time on the page that grows as the clock moves ("10 minutes ago")
 * is read again only with the next list. Until a list has been read once, nothing but the copy is
 * drawn; a later list keeps the layout of the one before it until its own read, in that same
 * unpainted commit, so no control a reader holds is taken away and drawn again for it.
 */
function TokenList({
  actions,
  now,
  tokens,
}: {
  actions: TokenActions;
  now: number;
  tokens: readonly AgentToken[];
}): ReactNode {
  const [endedOpen, setEndedOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const copy = useRef<HTMLDivElement>(null);
  const [need, setNeed] = useState<TableNeedRead>();
  const [column, setColumn] = useState<number>();
  const read = need?.tokens === tokens;
  useLayoutEffect(() => {
    const drawn = copy.current;
    if (read || drawn === null) return;
    setNeed({ tokens, width: drawn.getBoundingClientRect().width });
  }, [read, tokens]);
  useLayoutEffect(() => {
    const drawn = box.current;
    if (drawn === null) return;
    // The same width again, as a box that only grew taller reports, draws nothing anew.
    const measure = () => setColumn(drawn.getBoundingClientRect().width);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const sizes = new ResizeObserver(measure);
    sizes.observe(drawn);
    return () => sizes.disconnect();
  }, []);
  const table = need === undefined || column === undefined ? undefined : need.width <= column;
  const live: AgentToken[] = [];
  const ended: AgentToken[] = [];
  for (const token of tokens) (isLive(token, now) ? live : ended).push(token);
  const toggle =
    ended.length === 0 ? null : (
      <EndedToggle
        count={ended.length}
        onToggle={() => setEndedOpen((open) => !open)}
        open={endedOpen}
      />
    );
  return (
    <div className="mt-6" data-token-list="" ref={box}>
      {table === undefined ? null : table ? (
        <TableShell
          // A live token draws its Edit and Revoke, and an ended one the toggle of its group.
          holdsControls={tokens.length > 0}
          label="Agent tokens"
          size="snug"
        >
          <TokenTableHead fill />
          <TableBody>
            {tokens.length === 0 ? (
              <TableEmpty colSpan={TABLE_COLUMNS}>No agent tokens yet.</TableEmpty>
            ) : (
              <>
                {live.map((token) => (
                  <TokenRow actions={actions} key={token.id} live now={now} token={token} />
                ))}
                {toggle === null ? null : (
                  <TableRow>
                    <TableCell colSpan={TABLE_COLUMNS}>{toggle}</TableCell>
                  </TableRow>
                )}
                {endedOpen
                  ? ended.map((token) => (
                      <TokenRow
                        actions={actions}
                        key={token.id}
                        live={false}
                        now={now}
                        token={token}
                      />
                    ))
                  : null}
              </>
            )}
          </TableBody>
        </TableShell>
      ) : (
        // The container each card's days left is drawn by (`DAYS_LEFT_FORM`): with no padding of
        // its own, its content box is each card's width.
        <div className={`@container/token-cards rounded-xl border ${card}`}>
          {tokens.length === 0 ? (
            <p className={`px-3 py-5 text-sm ${textMutedOnSurface}`}>No agent tokens yet.</p>
          ) : (
            <>
              {live.length === 0 ? null : (
                <ul aria-label="Agent tokens">
                  {live.map((token) => (
                    <TokenCard actions={actions} key={token.id} live now={now} token={token} />
                  ))}
                </ul>
              )}
              {toggle === null ? null : (
                <div className={`px-3 ${live.length === 0 ? "" : `border-t ${borderDefault}`}`}>
                  {toggle}
                </div>
              )}
              {endedOpen && ended.length > 0 ? (
                <ul aria-label="Ended tokens" className={`border-t ${borderDefault}`}>
                  {ended.map((token) => (
                    <TokenCard
                      actions={actions}
                      key={token.id}
                      live={false}
                      now={now}
                      token={token}
                    />
                  ))}
                </ul>
              ) : null}
            </>
          )}
        </div>
      )}
      {read ? null : <TableNeed need={copy} now={now} tokens={tokens} />}
    </div>
  );
}

/**
 * Settings, "Agent tokens". Its groups, in this order:
 *
 * 1. The heading and its sentence, with the primary New token at the right, which opens the New
 *    token dialog (`NewTokenDialog`).
 * 2. A new token's value, shown once, which takes the focus as it is drawn: above the list, as
 *    GitHub shows a new token at the top of its own, so it stands in view once the New token
 *    dialog closes however many tokens are listed.
 * 3. The tokens (`TokenList`): a table of one line per token where the column holds the table
 *    these tokens need with a 40-character name whole, as the reader's browser measures it, and
 *    a card of three lines per token where it does not.
 * 4. Where the deployment serves Dispatch sign-ins, the box that tells a session or tool to use
 *    one.
 * 5. A mint whose answer was lost, with the offer to replace the token it made, and a refused
 *    mint while its dialog is closed.
 *
 * A token's Edit, and a tap on its name on a card, opens its dialog (`EditTokenDialog`), where
 * its scopes change.
 */
export function AgentTokensSection(): ReactNode {
  const queryClient = useQueryClient();
  // The sign-in guidance shows only where the deployment serves Dispatch sign-ins.
  const signInServed = useDispatchSignIn();
  /** Whether the New token dialog is open. */
  const [newTokenOpen, setNewTokenOpen] = useState(false);
  /** The id of the token whose dialog is open. */
  const [editing, setEditing] = useState<string>();
  const [shownToken, setShownToken] = useState<CreatedAgentToken>();
  /** The first line of the panel that shows a new token's value. */
  const shownHeading = useRef<HTMLHeadingElement>(null);
  // A new token's value takes the focus as it is drawn, so the page shows its panel, at the top
  // of the section, wherever the reader had scrolled. The New token dialog closes in the commit
  // that draws the value, and gives the focus back to New token in its passive cleanup
  // (`useDialog`); React runs every cleanup of a commit before any of its effects, so this
  // effect's focus lands after that one. A mint from a lost mint's offer opens no dialog, and its
  // value takes the focus all the same.
  useEffect(() => {
    if (shownToken !== undefined) shownHeading.current?.focus();
  }, [shownToken]);
  /** When the token list was last read again after a mint whose answer was lost. */
  const [rereadAt, setRereadAt] = useState<number | undefined>(undefined);
  const { copy, reset: resetCopyStatus, status: copyStatus } = useCopyFeedback();
  // A token passes its expiry while the page is open: the list reads the clock on the tick every
  // relative time follows, so the token moves under the ended tokens within it.
  useRelativeTimeTick();
  const now = Date.now();
  const tokens = useQuery({ queryKey: agentTokensQueryKey, queryFn: () => api.listAgentTokens() });
  // The scopes Dispatch says the person at this browser holds (`GET /api/v1/whoami`). Set P0 is
  // drawn, in the New token dialog and in the Edit dialog of each token that writes, only once
  // they name `p0`: while the read has not answered, where it failed, and where a build before p0
  // answered it, no box is drawn and the dialog mints as it did before p0. A failed read says
  // nothing on the page, since the rest of the section does not need it.
  const callerScopes = useQuery({
    queryKey: whoAmIScopesQueryKey,
    queryFn: () => api.whoAmIScopes(),
  });
  const offersP0 = callerScopes.data?.includes("p0") === true;
  // The New token dialog shows a refused mint beside the label it was refused over.
  const createToken = useKeyedWrite({
    inline: true,
    label: (input: {
      name: string;
      before: readonly string[];
      expiresAt: string;
      scopes: readonly DispatchTokenScope[];
    }) => `New agent token ${input.name}`,
    method: "POST",
    // The whole set the boxes hold, `read` among them for a read-only token, and the expiry.
    write: ({ expiresAt, name: label, scopes }, bounds) =>
      api.createAgentToken({ expires_at: expiresAt, name: label, scopes: [...scopes] }, bounds),
    onSuccess: (created) => {
      setNewTokenOpen(false);
      if (created === null) {
        // Minted, and its value - shown once only - is gone with the answer
        // (`createToken.unanswered`): the token is listed once the list is read again, and the
        // reader can replace it.
        setShownToken(undefined);
        void queryClient
          .invalidateQueries({ queryKey: agentTokensQueryKey })
          .then(() => setRereadAt(Date.now()));
        return;
      }
      const { token, ...safeToken } = created;
      // Each write's answer goes over any read of the list still out, which was asked before the
      // write and would put back the list without it (`replaceQueryData`).
      replaceQueryData<AgentToken[]>(queryClient, agentTokensQueryKey, (current = []) => [
        safeToken,
        ...current,
      ]);
      setShownToken(created);
      resetCopyStatus();
    },
  });
  const revokeToken = useKeyedWrite({
    label: (id: string) => `Agent token ${id} revoked`,
    method: "DELETE",
    write: (id: string, bounds) => api.revokeAgentToken(id, bounds),
    onSuccess: (_result, id) => {
      replaceQueryData<AgentToken[]>(queryClient, agentTokensQueryKey, (current = []) =>
        current.map((token) =>
          token.id === id ? { ...token, revoked_at: new Date().toISOString() } : token
        )
      );
    },
  });
  /** One writing token's scopes, written as the whole set the token is to hold, which never holds
   *  `read`: what its Edit dialog's boxes hold, and each word it holds that the dialog does not
   *  draw (`scopesAfterChoice`). The list reads the set back from the answer, so its labels follow
   *  the write rather than the press. The Edit dialog shows a refused change itself. */
  const setTokenScopes = useKeyedWrite({
    inline: true,
    label: (input: { id: string; name: string; scopes: DispatchScope[] }) =>
      `What agent token ${input.name} may do`,
    method: "PATCH",
    write: (input, bounds) => api.setAgentTokenScopes(input.id, input.scopes, bounds),
    onSuccess: (updated, input) => {
      replaceQueryData<AgentToken[]>(queryClient, agentTokensQueryKey, (current = []) =>
        current.map((token) =>
          token.id === input.id ? (updated ?? { ...token, scopes: input.scopes }) : token
        )
      );
      setEditing((open) => (open === input.id ? undefined : open));
    },
  });
  /** Every token the page lists now, read at a press. */
  const listedIds = () => (tokens.data ?? []).map((token) => token.id);
  const mint = ({ expiresAt, name, scopes }: NewTokenInput) => {
    createToken.mutate({
      before: listedIds(),
      expiresAt: expiresAt.toISOString(),
      name,
      scopes,
    });
  };
  /** A mint whose value was lost with its answer, until the next mint or the reader writes
   *  another label: the press's label and listed tokens, and whether the list has been read
   *  again since it landed. */
  const unanswered = createToken.unanswered;
  const lost: LostMint | null =
    unanswered === undefined
      ? null
      : {
          before: unanswered.variables.before,
          label: unanswered.variables.name,
          listed: rereadAt !== undefined && rereadAt >= unanswered.at,
        };
  const candidates = lost === null ? [] : lostTokens(tokens.data, lost);
  /** Revokes `token` - once the reader confirms it, by its label and when it was made - and then
   *  mints another under its label, holding the scopes the lost one held, to the same expiry. */
  const replaceLost = (token: AgentToken) => {
    const made = new Date(token.created_at).toLocaleString();
    if (
      !window.confirm(
        `Revoke “${token.name}”, created ${made}? Agents using it stop working at once, and a new token “${token.name}” is minted in its place.`
      )
    ) {
      return;
    }
    revokeToken.mutate(token.id, {
      onSuccess: () =>
        createToken.mutate({
          before: listedIds(),
          expiresAt: token.expires_at,
          name: token.name,
          scopes: heldScopes(token.scopes),
        }),
    });
  };
  const replacing = revokeToken.isPending || createToken.isPending;
  const copyToken = () => {
    if (shownToken === undefined) {
      return;
    }
    copy(shownToken.token);
  };
  const actions: TokenActions = {
    edit: (token) => {
      // An Edit dialog opens on no refusal of an earlier one; a change still out stays out, and
      // holds this dialog's Save and boxes until it is answered, as one change at a time is made.
      if (!setTokenScopes.isPending) setTokenScopes.reset();
      setEditing(token.id);
    },
    revoke: (token) => {
      if (
        window.confirm(
          `Revoke ${token.name}? Agents using this token will stop working immediately.`
        )
      ) {
        revokeToken.mutate(token.id);
      }
    },
    revoking: revokeToken.isPending,
  };
  const edited = tokens.data?.find((token) => token.id === editing);
  const mintRefusal = createToken.isError ? (
    <QueryError
      message={
        stoppedNote(createToken, "the new agent token", "made") ??
        "Couldn't create the agent token."
      }
      onRetry={createToken.retry}
      retrying={createToken.isPending}
    />
  ) : null;

  return (
    <section aria-labelledby="agent-tokens-heading">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="agent-tokens-heading">
            Agent tokens
          </h2>
          <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
            Create a token for an agent you run. Its writes are attributed to you.
          </p>
        </div>
        <button
          className={`shrink-0 ${settingsSubmitButton}`}
          onClick={() => setNewTokenOpen(true)}
          type="button"
        >
          New token
        </button>
      </div>

      {shownToken === undefined ? null : (
        <div className={`mt-6 rounded-xl border p-4 ${card}`} role="status">
          <h3
            className={`font-medium outline-none ${textPrimaryOnSurface}`}
            ref={shownHeading}
            tabIndex={-1}
          >
            Copy this token now. It will not be shown again.
          </h3>
          <div className="mt-3 flex flex-col gap-3 sm:flex-row sm:items-center">
            <code
              className={`break-all rounded-md px-3 py-2 select-text ${surfaceMutedBg} ${textPrimaryOnSurface}`}
            >
              {shownToken.token}
            </code>
            <button
              className={`min-h-11 rounded-md px-4 py-2 font-medium ${primaryButtonBg} ${primaryButtonHoverBg}`}
              onClick={copyToken}
              type="button"
            >
              Copy token
            </button>
          </div>
          {copyStatus === "idle" ? null : (
            <p
              aria-live="polite"
              className={`mt-2 text-sm ${copyStatus === "copied" ? successText : dangerText}`}
            >
              {copyStatus === "copied" ? "Copied" : "Copy failed - select the text"}
            </p>
          )}
          <p className={`mt-4 text-sm ${textSecondaryOnSurface}`}>
            Put this in <code>~/.config/legion/envoy.json</code>:
          </p>
          <pre
            className={`mt-2 overflow-x-auto rounded-md p-3 text-sm ${surfaceMutedBg} ${textPrimaryOnSurface}`}
          >
            <code>
              {JSON.stringify(
                {
                  dispatch: {
                    enabled: true,
                    serverUrl: window.location.origin,
                    token: shownToken.token,
                  },
                },
                null,
                2
              )}
            </code>
          </pre>
          <p className={`mt-2 text-sm ${textSecondaryOnSurface}`}>
            If the file exists, replace its <code>dispatch</code> section with this one and keep the
            rest. A session under a named omp profile, or with <code>CLAUDE_CONFIG_DIR</code> set,
            reads the <code>envoy.json</code> in that directory instead; any other session reads the
            file <code>ENVOY_CONFIG_FILE</code> names when it is set.
          </p>
          <p className={`mt-4 text-sm ${textSecondaryOnSurface}`}>
            Or set these environment variables:
          </p>
          <pre
            className={`mt-2 overflow-x-auto rounded-md p-3 text-sm ${surfaceMutedBg} ${textPrimaryOnSurface}`}
          >
            <code>{`DISPATCH_URL=${window.location.origin}\nDISPATCH_TOKEN=${shownToken.token}`}</code>
          </pre>
        </div>
      )}

      {tokens.isPending ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading agent tokens…</p>
      ) : null}
      {tokens.isError ? (
        <div className="mt-6">
          <QueryError
            message="Couldn't load agent tokens."
            onRetry={() => void tokens.refetch()}
            retrying={tokens.isFetching}
          />
        </div>
      ) : null}
      {tokens.isSuccess ? <TokenList actions={actions} now={now} tokens={tokens.data} /> : null}

      {signInServed ? (
        <div className={`mt-6 rounded-xl border p-4 ${borderDefault}`}>
          <h3 className={`text-base font-semibold ${textPrimaryOnCanvas}`}>
            Sign in a session or tool
          </h3>
          <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
            A session or tool that needs Dispatch alone can use a Dispatch sign-in instead of a
            personal token. Run this in your own terminal, with the secrets broker's address:
          </p>
          <code className={`mt-2 block text-sm ${textPrimaryOnSurface}`}>
            AGENT_SECRETS_URL=&lt;broker&gt; dispatch login --device --person &lt;you&gt; --scope
            person
          </code>
          <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
            Approve the code it prints on{" "}
            {/* A link inside the sentence keeps its line box below 1280 px rather than taking the
                44 px floor every other link takes there, which broke the sentence. */}
            <a className="dispatch-inline-link" href="/credentials/machine">
              Machine login
            </a>
            , then start each session with <code>AGENT_SECRETS_MACHINE_IDENTITY=device-login</code>.
            Whatever you approve, the session writes in Dispatch and works on Envoy as its own
            session within your projects; {ACT_AS_YOU.label} adds acting as you. To let it make work
            P0 too, setting P0 or moving, clearing or filing work under a P0 issue, run it with{" "}
            <code>--scope person,p0</code> and tick {SET_P0.label} when you approve it. To ask for
            no scope, run it with <code>--scope none</code>.
          </p>
        </div>
      ) : null}

      {lost === null ? null : (
        <div className="mt-4 space-y-2">
          <LandedWithoutAnswer what={`Token “${lost.label}”`}>
            Its value is shown only once and was lost with the answer, so revoke it and mint
            another.
          </LandedWithoutAnswer>
          {!lost.listed ? (
            <p className={`text-sm ${textMutedOnCanvas}`} role="status">
              Looking for it…
            </p>
          ) : candidates.length === 0 ? (
            <p className={`text-sm ${textSecondaryOnCanvas}`} role="status">
              No live token “{lost.label}” made since you pressed Create token is listed, so none
              was revoked.
            </p>
          ) : candidates.length === 1 ? (
            <button
              className={settingsSubmitButton}
              {...heldPress(replacing, () => {
                if (candidates[0] !== undefined) replaceLost(candidates[0]);
              })}
              type="button"
            >
              Revoke it and mint another
            </button>
          ) : (
            <>
              <p className={`text-sm ${textSecondaryOnCanvas}`}>
                {candidates.length} live tokens “{lost.label}” were made since you pressed Create
                token. Pick the one to revoke:
              </p>
              <ul className="space-y-2">
                {candidates.map((token) => (
                  <li key={token.id}>
                    <button
                      className={settingsSubmitButton}
                      {...heldPress(replacing, () => replaceLost(token))}
                      type="button"
                    >
                      Revoke the one created {new Date(token.created_at).toLocaleString()}
                    </button>
                  </li>
                ))}
              </ul>
            </>
          )}
        </div>
      )}
      {/* A refused mint stands in its dialog while the dialog is open, and here once it is not. */}
      {mintRefusal === null || newTokenOpen ? null : <div className="mt-4">{mintRefusal}</div>}

      {newTokenOpen ? (
        <NewTokenDialog
          minting={createToken.isPending}
          offered={offersP0 ? MINT_SCOPES : MINT_SCOPES_WITHOUT_P0}
          onCancel={() => setNewTokenOpen(false)}
          onLabelChange={createToken.forgetUnanswered}
          onMint={mint}
          refusal={mintRefusal}
        />
      ) : null}
      {edited === undefined ? null : (
        <EditTokenDialog
          key={edited.id}
          live={isLive(edited, now)}
          now={now}
          offered={offersP0 ? WRITING_SCOPES : WRITING_SCOPES_WITHOUT_P0}
          onCancel={() => setEditing(undefined)}
          onSave={(scopes) => setTokenScopes.mutate({ id: edited.id, name: edited.name, scopes })}
          refusal={
            setTokenScopes.isError && setTokenScopes.variables?.id === edited.id ? (
              <QueryError
                message={
                  stoppedNote(setTokenScopes, `the scopes of ${edited.name}`, "changed") ??
                  refusedNote(`change what ${edited.name} may do`, setTokenScopes.error)
                }
                onRetry={setTokenScopes.retry}
                retrying={setTokenScopes.isPending}
              />
            ) : null
          }
          saving={setTokenScopes.isPending}
          token={edited}
        />
      )}
    </section>
  );
}
