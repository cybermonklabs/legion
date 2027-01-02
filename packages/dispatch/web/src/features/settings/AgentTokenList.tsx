import type { AgentToken } from "@legion/contracts/dispatch-api-v2";
import { Button, CONTROL_ROW, DisclosureButton, TextButton } from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { armHeldClick } from "../../components/held-press";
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
import { inlineWarningText } from "../../theme/classes";
import {
  borderDefault,
  card,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { revokerOf, tokenPrefix } from "./AgentTokenDialogs";
import { daysLeftLabel, expiryState, fullDate, readExpiry, shortDate } from "./agent-token-expiry";
import { heldScopes, ScopeLabels } from "./agent-token-scopes";

const NAME_CHARACTERS = 40;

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

function RevokedOn({
  className,
  date,
  person,
  token,
}: {
  className: string;
  date: (at: Date) => string;
  person: string | undefined;
  token: AgentToken;
}): ReactNode {
  if (token.revoked_at === null) return null;
  const at = new Date(token.revoked_at);
  const by = revokerOf(token, person);
  return (
    <span className={className} title={`Revoked ${at.toLocaleString()}${by.words}`}>
      Revoked <FixedTimestamp at={token.revoked_at}>{date(at)}</FixedTimestamp>
      {by.another ? by.words : null}
    </span>
  );
}

function CardFacts({
  live,
  now,
  person,
  token,
}: {
  live: boolean;
  now: number;
  person: string | undefined;
  token: AgentToken;
}) {
  const line = useRef<HTMLParagraphElement>(null);
  const at = readExpiry(token.expires_at);
  const state = expiryState(token.expires_at, now);
  const soon = live && state === "soon";
  const dot = <span aria-hidden="true"> · </span>;
  const revoked = token.revoked_at !== null;
  const dates =
    at === undefined
      ? []
      : soon
        ? [...new Set([daysLeftLabel(at, now), daysLeftLabel(at, now, "short")])]
        : [shortDate(at)];
  const forms = Math.max(dates.length, 1) + 1;
  const form = useLineForm(
    line,
    `${now} ${live} ${token.created_at} ${token.last_used_at} ${token.expires_at} ${token.revoked_at}`,
    forms
  );
  const tight = form === forms - 1;
  const end = revoked ? (
    <RevokedOn className={textSecondaryOnSurface} date={shortDate} person={person} token={token} />
  ) : state === "expired" ? (
    <span className={textSecondaryOnSurface}>Expired</span>
  ) : at === undefined ? null : (
    <>
      Expires{" "}
      <FixedTimestamp
        at={token.expires_at}
        className={soon ? inlineWarningText : textSecondaryOnSurface}
        title={at.toLocaleString()}
      >
        {dates[Math.min(form, dates.length - 1)]}
      </FixedTimestamp>
    </>
  );
  return (
    <p
      className={`mt-2 text-xs ${revoked ? "wrap-anywhere" : "truncate"} ${tight ? "tracking-tighter" : ""} ${textMutedOnSurface}`}
      ref={line}
    >
      Created <ShortTime at={token.created_at} now={now} />
      {dot}
      Used{" "}
      {token.last_used_at === null ? (
        <span className={textSecondaryOnSurface}>never</span>
      ) : (
        <ShortTime at={token.last_used_at} now={now} />
      )}
      {end === null ? null : (
        <>
          {dot}
          {end}
        </>
      )}
    </p>
  );
}

export interface TokenActions {
  readonly edit: (token: AgentToken, opener: HTMLElement) => void;
  readonly revoke: (token: AgentToken) => void;
  readonly held: boolean;
  readonly revoking: string | undefined;
}

function TokenButtons({
  actions,
  token,
}: {
  actions: TokenActions | null;
  token: AgentToken;
}): ReactNode {
  const revoking = actions?.revoking === token.id;
  return (
    <>
      <Button
        aria-label={`Edit ${token.name}`}
        data-edit-token={actions === null ? undefined : token.id}
        onClick={actions === null ? undefined : (event) => actions.edit(token, event.currentTarget)}
        variant="link"
      >
        Edit
      </Button>
      <Button
        aria-label={`${revoking ? "Revoking" : "Revoke"} ${token.name}`}
        onClick={
          actions === null
            ? undefined
            : (event) => {
                armHeldClick(event);
                actions.revoke(token);
              }
        }
        pending={actions?.held}
        variant="link-danger"
      >
        {revoking ? "Revoking…" : "Revoke"}
      </Button>
    </>
  );
}

function TokenRow({
  actions,
  live,
  now,
  person,
  token,
}: {
  actions: TokenActions | null;
  live: boolean;
  now: number;
  person: string | undefined;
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
      <TableCell tone={live ? "secondary" : "muted"} wrap="nowrap">
        <code className="font-mono text-xs">{tokenPrefix(token)}</code>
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
        <div className={`${CONTROL_ROW} justify-end`}>
          {live ? (
            <TokenButtons actions={actions} token={token} />
          ) : (
            <RevokedOn
              className={`text-xs ${textMutedOnSurface}`}
              date={fullDate}
              person={person}
              token={token}
            />
          )}
        </div>
      </TableCell>
    </TableRow>
  );
}

function TokenCard({
  actions,
  live,
  now,
  person,
  token,
}: {
  actions: TokenActions;
  live: boolean;
  now: number;
  person: string | undefined;
  token: AgentToken;
}): ReactNode {
  const line = useRef<HTMLDivElement>(null);
  const held = heldScopes(token.scopes);
  const tight = useLineForm(line, `${tokenPrefix(token)} ${held.join(" ")}`, 2) === 1;
  return (
    <li className={`border-b px-3 py-3 last:border-0 touch-floor:pt-0 ${borderDefault}`}>
      <div className="flex items-center gap-4">
        <TextButton
          onClick={(event) => actions.edit(token, event.currentTarget)}
          title={`${token.name} · ${tokenPrefix(token)}`}
          tone={live ? "default" : "muted"}
        >
          {token.name}
        </TextButton>
        {live ? (
          <TokenButtons actions={actions} token={token} />
        ) : token.revoked_at === null ? null : (
          <span className={`text-sm ${textMutedOnSurface}`}>Revoked</span>
        )}
      </div>
      <div
        className={`mt-2 flex min-w-0 gap-2 text-xs touch-floor:mt-0 ${tight ? "items-baseline tracking-tighter" : "items-center"}`}
        ref={line}
      >
        <code className={`shrink-0 font-mono text-xs ${textSecondaryOnSurface}`}>
          {tokenPrefix(token)}
        </code>
        <ScopeLabels held={held} subject={token.name} tight={tight} />
      </div>
      <CardFacts live={live} now={now} person={person} token={token} />
    </li>
  );
}

interface LineRead {
  readonly key: string;
  readonly widths: readonly number[];
}

const UNREAD: readonly number[] = [];

function useFacesArrived(): number {
  const [faces, setFaces] = useState(0);
  useLayoutEffect(() => {
    const arrived = () => setFaces((count) => count + 1);
    document.fonts?.addEventListener("loadingdone", arrived);
    return () => document.fonts?.removeEventListener("loadingdone", arrived);
  }, []);
  return faces;
}

function useLineForm(line: RefObject<HTMLElement | null>, content: string, forms: number): number {
  const faces = useFacesArrived();
  const [read, setRead] = useState<LineRead>();
  const [room, setRoom] = useState<number>();
  const key = `${faces} ${room} ${forms} ${content}`;
  const widths = read?.key === key ? read.widths : UNREAD;
  const fits = widths.findIndex((width) => room !== undefined && width <= room);
  const form = fits === -1 ? widths.length : fits;
  useLayoutEffect(() => {
    const drawn = line.current;
    if (drawn === null || room === undefined || fits !== -1 || form === forms - 1) return;
    const words = drawn.ownerDocument.createRange();
    words.selectNodeContents(drawn);
    setRead({ key, widths: [...widths, words.getBoundingClientRect().width] });
  }, [fits, form, forms, key, line, room, widths]);
  useLayoutEffect(() => {
    const drawn = line.current;
    if (drawn === null) return;
    const measure = () => setRoom(drawn.getBoundingClientRect().width);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const sizes = new ResizeObserver(measure);
    sizes.observe(drawn);
    return () => sizes.disconnect();
  }, [line]);
  return form;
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
  person,
  tokens,
}: {
  need: RefObject<HTMLDivElement | null>;
  now: number;
  person: string | undefined;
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
                person={person}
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
  readonly faces: number;
  readonly person: string | undefined;
  readonly tokens: readonly AgentToken[];
  readonly width: number;
}

export function TokenList({
  actions,
  now,
  person,
  tokens,
}: {
  actions: TokenActions;
  now: number;
  person: string | undefined;
  tokens: readonly AgentToken[];
}): ReactNode {
  const [endedOpen, setEndedOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const copy = useRef<HTMLDivElement>(null);
  const faces = useFacesArrived();
  const [need, setNeed] = useState<TableNeedRead>();
  const [column, setColumn] = useState<number>();
  const read = need?.tokens === tokens && need.person === person && need.faces === faces;
  useLayoutEffect(() => {
    const drawn = copy.current;
    if (read || drawn === null) return;
    setNeed({ faces, person, tokens, width: drawn.getBoundingClientRect().width });
  }, [faces, person, read, tokens]);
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
      <DisclosureButton onClick={() => setEndedOpen((open) => !open)} open={endedOpen}>
        {`Ended tokens (${ended.length})`}
      </DisclosureButton>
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
                  <TokenRow
                    actions={actions}
                    key={token.id}
                    live
                    now={now}
                    person={person}
                    token={token}
                  />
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
                        person={person}
                        token={token}
                      />
                    ))
                  : null}
              </>
            )}
          </TableBody>
        </TableShell>
      ) : (
        <div className={`rounded-lg border ${card}`}>
          {tokens.length === 0 ? (
            <p className={`px-3 py-4 text-sm ${textMutedOnSurface}`}>No agent tokens yet.</p>
          ) : (
            <>
              {live.length === 0 ? null : (
                <ul aria-label="Agent tokens">
                  {live.map((token) => (
                    <TokenCard
                      actions={actions}
                      key={token.id}
                      live
                      now={now}
                      person={person}
                      token={token}
                    />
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
                      person={person}
                      token={token}
                    />
                  ))}
                </ul>
              ) : null}
            </>
          )}
        </div>
      )}
      {read ? null : <TableNeed need={copy} now={now} person={person} tokens={tokens} />}
    </div>
  );
}
