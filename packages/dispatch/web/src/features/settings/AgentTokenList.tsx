import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";

import type { AgentToken } from "../../api/types";
import { glyphTarget } from "../../components/control-names";
import { heldPress } from "../../components/held-press";
import { FixedTimestamp, Timestamp } from "../../components/list/age";
import { relativeTimeLabel } from "../../components/list/relative-time";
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
import { tokenPrefix } from "./AgentTokenDialogs";
import { daysLeftLabel, expiryState, fullDate, readExpiry, shortDate } from "./agent-token-expiry";
import { heldScopes, ScopeLabels } from "./agent-token-scopes";

const NAME_CHARACTERS = 40;

const DAYS_LEFT_FORM = {
  long: "hidden @min-[22.25rem]/token-cards:inline",
  short: "@min-[22.25rem]/token-cards:hidden",
} as const;

const TABLE_COLUMNS = 7;

export function isLive(token: AgentToken, now: number): boolean {
  return token.revoked_at === null && expiryState(token.expires_at, now) !== "expired";
}

function ExpiryCell({ live, now, token }: { live: boolean; now: number; token: AgentToken }) {
  const at = readExpiry(token.expires_at);
  if (at === undefined) return null;
  const state = expiryState(token.expires_at, now);
  const soon = live && state === "soon";
  return (
    <FixedTimestamp
      at={token.expires_at}
      className={soon ? inlineWarningText : undefined}
      title={at.toLocaleString()}
    >
      {state === "expired"
        ? "Expired"
        : soon
          ? `${shortDate(at)} · ${daysLeftLabel(at, now)}`
          : fullDate(at)}
    </FixedTimestamp>
  );
}

function ShortTime({ at, now }: { at: string; now: number }): ReactNode {
  const date = new Date(at);
  return (
    <FixedTimestamp at={at} className={textSecondaryOnSurface} title={date.toLocaleString()}>
      {relativeTimeLabel(date, now, "short")}
    </FixedTimestamp>
  );
}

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
      <FixedTimestamp
        at={token.expires_at}
        className={soon ? inlineWarningText : textSecondaryOnSurface}
        title={at.toLocaleString()}
      >
        {soon ? <DaysLeft at={at} now={now} /> : shortDate(at)}
      </FixedTimestamp>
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

export interface TokenActions {
  readonly edit: (token: AgentToken) => void;
  readonly revoke: (token: AgentToken) => void;
  readonly revoking: boolean;
}

const editButton = `text-sm font-medium ${linkText} ${linkHoverText}`;

const revokeButton = `text-sm font-medium refused:cursor-not-allowed refused:opacity-50 ${dangerText} ${dangerHoverText}`;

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

function TokenRow({
  actions,
  live,
  now,
  token,
}: {
  actions: TokenActions | null;
  live: boolean;
  now: number;
  token: AgentToken;
}): ReactNode {
  return (
    <TableRow tone={live ? "default" : "muted"}>
      {actions === null ? (
        <TableCell tone={live ? "primary" : "muted"} weight="medium" wrap="nowrap">
          {}
          {Array.from(token.name).slice(0, NAME_CHARACTERS).join("")}
        </TableCell>
      ) : (
        <TableCell tone={live ? "primary" : "muted"} weight="medium">
          {}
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
        {}
        <div className="flex items-center justify-end">
          <TokenButtons actions={actions} live={live} size={`${glyphTarget.comfortable} px-1`} token={token} />
        </div>
      </TableCell>
    </TableRow>
  );
}

function TokenCard({
  actions,
  live,
  now,
  token,
}: {
  actions: TokenActions;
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
          className={`flex min-w-0 flex-1 items-center text-left text-sm font-medium ${live ? textPrimaryOnSurface : textMutedOnSurface}`}
          onClick={() => actions.edit(token)}
          type="button"
        >
          {}
          <TruncatedText title={`${token.name} · ${tokenPrefix(token)}`}>
            {token.name}
          </TruncatedText>
        </button>
        <TokenButtons actions={actions} live={live} size={`${glyphTarget.comfortable} px-1`} token={token} />
      </div>
      <div
        className={`flex min-w-0 items-center gap-2 text-xs xl:mt-2 ${tight ? "tracking-tighter" : ""}`}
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

interface LineNeedRead {
  readonly key: string;
  readonly width: number;
}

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

function TokenTableHead({ fill }: { fill: boolean }): ReactNode {
  return (
    <TableHead>
      {}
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

interface TableNeedRead {
  readonly tokens: readonly AgentToken[];
  readonly width: number;
}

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
        <TableShell holdsControls={tokens.length > 0} label="Agent tokens" size="snug">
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
