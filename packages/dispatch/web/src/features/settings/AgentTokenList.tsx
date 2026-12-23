import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";

import type { AgentToken } from "../../api/types";
import { heldPress } from "../../components/held-press";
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
import { dangerHoverText, inlineWarningText, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  disclosureButtonText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { relativeTimeLabel } from "../refs/relative-time";
import { Timestamp } from "../refs/Timestamp";
import { tokenPrefix } from "./AgentTokenDialogs";
import { daysLeftLabel, expiryState, fullDate, readExpiry, shortDate } from "./agent-token-expiry";
import { heldScopes, ScopeLabels } from "./agent-token-scopes";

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
 * loads no font file (every age from 10 to 12 months and every day from 2 to 7 measures the
 * same), beside the card's 12 px of padding a side. A narrower card, as a 390 px phone's 340 px
 * one, takes the narrow words ("in 6d"). `hidden` is `display: none`, so a screen reader reads
 * the drawn form alone. Written whole, since Tailwind generates only the class strings it finds
 * in the source.
 */
const DAYS_LEFT_FORM = {
  long: "hidden @min-[22.25rem]/token-cards:inline",
  short: "@min-[22.25rem]/token-cards:hidden",
} as const;

/** The columns of the table, Name to the actions, which the line of the empty list and of the
 *  ended tokens' toggle spans. */
const TABLE_COLUMNS = 7;

/** Whether `token` can still be used at `now`: neither revoked nor past its expiry. */
export function isLive(token: AgentToken, now: number): boolean {
  return token.revoked_at === null && expiryState(token.expires_at, now) !== "expired";
}

/** A token's expiry in the table's Expires column: the date; from 7 days before it, the day and
 *  the days left, in the warning colour; and "Expired" past it. An ended token's is plain: a
 *  revoked token's date, or "Expired". The whole date and time is the title. An expiry this build
 *  cannot read (`readExpiry`) draws nothing. */
function ExpiryCell({ live, now, token }: { live: boolean; now: number; token: AgentToken }) {
  const at = readExpiry(token.expires_at);
  if (at === undefined) return null;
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
 *  from 7 days before it, the days left alone (`DaysLeft`), in the warning colour. A live token
 *  whose expiry this build cannot read (`readExpiry`) names no expiry. An ended card names how it
 *  ended instead, "Expired" or "Revoked": a date without its year shows only on a live card, since
 *  a revoked token's date can be a year past a live one's of the same day and month. */
function CardFacts({ live, now, token }: { live: boolean; now: number; token: AgentToken }) {
  const at = readExpiry(token.expires_at);
  const soon = live && expiryState(token.expires_at, now) === "soon";
  const dot = <span aria-hidden="true"> · </span>;
  const expiry = !live ? (
    <span className={textSecondaryOnSurface}>
      {token.revoked_at === null ? "Expired" : "Revoked"}
    </span>
  ) : at === undefined ? null : (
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
  );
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
      {expiry === null ? null : (
        <>
          {dot}
          {expiry}
        </>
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
export interface TokenActions {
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
 * One token's card, three lines, in this order, and a fourth only where its scopes need it:
 *
 * 1. The name, a button that opens the token's dialog, on one line: whole where it fits, and cut
 *    with an ellipsis only where it does not. Then Edit and Revoke (or "Revoked"), which stay on
 *    this line whatever the name. Below `xl`, where every button takes the app's 44 px touch
 *    floor (`styles.css`), a phone among those widths, each is a 44 px square and the line is
 *    44 px tall; from `xl`, at desktop width, each is its words alone, and the card keeps 12 px
 *    above the line and 8 px under it.
 * 2. The prefix, then the scopes' short labels. A card whose line does not hold them with the
 *    pills' padding takes the line's tight form (`useTightLine`): the pills without their side
 *    padding and the letters closer, at the same 12 px text. Labels that the tight line still
 *    cannot hold wrap onto a further line, beside which the prefix keeps the first line's place.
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
  const line = useRef<HTMLDivElement>(null);
  const held = heldScopes(token.scopes);
  const tight = useTightLine(line, `${tokenPrefix(token)} ${held.join(" ")}`);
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
      <div
        className={`flex min-w-0 gap-2 text-xs xl:mt-2 ${tight ? "items-baseline tracking-tighter" : "items-center"}`}
        ref={line}
      >
        <span className={`shrink-0 font-mono text-xs ${textSecondaryOnSurface}`}>
          {tokenPrefix(token)}
        </span>
        <ScopeLabels held={held} subject={token.name} tight={tight} />
      </div>
      <CardFacts live={live} now={now} token={token} />
    </li>
  );
}

/** What a card's second line needs, read off its padded form, and the key it was read for: the
 *  typefaces loaded so far and the line's content. */
interface LineNeedRead {
  readonly key: string;
  readonly width: number;
}

/**
 * Whether a card's second line, its prefix and its scopes' short labels, takes the tight form: a
 * line that holds its pills with their padding keeps them, as the approved pictures draw them,
 * and only a line they would run past takes the tight form.
 *
 * The line's need is its padded form's width, from its left edge to its last box's right edge.
 * The padded form is drawn in the commit that brings `content` (the prefix and the scopes) or a
 * typeface (`loadingdone`) it has not been read for, read in that commit's layout phase, and
 * drawn tight in the next commit where it needs to be, before the browser paints. The room is the
 * line's own width, read as it mounts and by a ResizeObserver each time it resizes, as `TokenList`
 * reads its own, so a change of width alone compares the need already read with the new room and
 * draws no padded form again.
 */
function useTightLine(line: RefObject<HTMLDivElement | null>, content: string): boolean {
  const [faces, setFaces] = useState(0);
  const [need, setNeed] = useState<LineNeedRead>();
  const [room, setRoom] = useState<number>();
  const key = `${faces} ${content}`;
  const width = need?.key === key ? need.width : undefined;
  useLayoutEffect(() => {
    const drawn = line.current;
    if (width !== undefined || drawn === null) return;
    const last = drawn.lastElementChild;
    const left = drawn.getBoundingClientRect().left;
    setNeed({ key, width: last === null ? 0 : last.getBoundingClientRect().right - left });
  }, [key, line, width]);
  useLayoutEffect(() => {
    const drawn = line.current;
    if (drawn === null) return;
    const measure = () => setRoom(drawn.getBoundingClientRect().width);
    measure();
    const fonts = typeof document === "undefined" ? undefined : document.fonts;
    const arrived = () => setFaces((count) => count + 1);
    fonts?.addEventListener("loadingdone", arrived);
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    sizes?.observe(drawn);
    return () => {
      sizes?.disconnect();
      fonts?.removeEventListener("loadingdone", arrived);
    };
  }, [line]);
  return width !== undefined && room !== undefined && width > room;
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
export function TokenList({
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
