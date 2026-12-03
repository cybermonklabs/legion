import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";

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
import { useMediaQuery } from "../shell/useDialog";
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

/** Where the token list is a table: from Tailwind's `lg`, 1024 px, the first of the app's widths
 *  from which Settings' column (`max-w-4xl`, `SettingsPage.tsx`) is its whole 896 px at every
 *  window width - the sidebar takes its 320 px only from `xl`, where 1280 px still leaves 912 -
 *  and 896 px holds every column at its content width with room left for the name. Below it the
 *  column narrows with the window, and each token is a card (390 px, a phone, among them). */
const TOKEN_TABLE_QUERY = "(width >= 64rem)";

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

/** A card's third line, 8 px under its second: when the token was made, last used and expires, at
 *  12 px with a middle dot between the three. A live token's expiry is its date without the year;
 *  from 7 days before it, the days left alone in the narrow words the ages take ("in 6d",
 *  "tomorrow", "today"), in the warning colour, so the longest line fits a phone. An ended card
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
            {soon ? daysLeftLabel(at, now, "short") : shortDate(at)}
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
 *  the 44 px square a finger takes on a card. */
function TokenButtons({
  actions,
  live,
  size,
  token,
}: {
  actions: TokenActions;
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
        onClick={() => actions.edit(token)}
        type="button"
      >
        Edit
      </button>
      <button
        aria-label={`Revoke ${token.name}`}
        className={`${size} ${revokeButton}`}
        {...heldPress(actions.revoking, () => actions.revoke(token))}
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
 * its content's width. An ended token's line is muted.
 */
function TokenRow({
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
    <TableRow tone={live ? "default" : "muted"}>
      <TableCell tone={live ? "primary" : "muted"} weight="medium">
        {/* No width of its own (`w-0`) and the cell's whole width (`min-w-full`): the name gives
            the column no width, so the column takes what the others leave, and is cut there. */}
        <div className="w-0 min-w-full truncate" title={`${token.name} · ${tokenPrefix(token)}`}>
          {token.name}
        </div>
      </TableCell>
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
 * 1. The name, a button that opens the token's dialog, cut with an ellipsis; then Edit and Revoke
 *    (or "Revoked"), each a 44 px square, which stay on this line whatever the name.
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
    <li className={`border-b px-3 pb-3 last:border-0 ${borderDefault}`}>
      <div className="flex items-center gap-1">
        <button
          className={`min-h-11 min-w-0 flex-1 text-left text-sm font-medium ${live ? textPrimaryOnSurface : textMutedOnSurface}`}
          onClick={() => actions.edit(token)}
          type="button"
        >
          {/* Cut, the name keeps its whole self and the prefix as its title, as a row's does. */}
          <TruncatedText title={`${token.name} · ${tokenPrefix(token)}`}>
            {token.name}
          </TruncatedText>
        </button>
        <TokenButtons actions={actions} live={live} size="min-h-11 min-w-11 px-1" token={token} />
      </div>
      <div className="flex min-w-0 items-center gap-2">
        <span className={`shrink-0 font-mono text-xs ${textSecondaryOnSurface}`}>
          {tokenPrefix(token)}
        </span>
        <ScopeLabels held={heldScopes(token.scopes)} subject={token.name} />
      </div>
      <CardFacts live={live} now={now} token={token} />
    </li>
  );
}

/** The list of tokens at the width a table fits, and as cards below it (`TOKEN_TABLE_QUERY`):
 *  the live tokens in the list's order, then the revoked and the expired ones under the closed
 *  toggle "Ended tokens (N)". */
function TokenList({
  actions,
  now,
  tokens,
}: {
  actions: TokenActions;
  now: number;
  tokens: readonly AgentToken[];
}): ReactNode {
  const table = useMediaQuery(TOKEN_TABLE_QUERY);
  const [endedOpen, setEndedOpen] = useState(false);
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
  if (table) {
    return (
      <TableShell
        className="mt-6"
        // A live token draws its Edit and Revoke, and an ended one the toggle of its group.
        holdsControls={tokens.length > 0}
        label="Agent tokens"
        size="snug"
      >
        <TableHead>
          {/* The one column with no width of its own content: it takes what the others leave. */}
          <TableHeadCell style={{ width: "100%" }}>Name</TableHeadCell>
          <TableHeadCell>Token</TableHeadCell>
          <TableHeadCell>Scopes</TableHeadCell>
          <TableHeadCell>Created</TableHeadCell>
          <TableHeadCell>Last used</TableHeadCell>
          <TableHeadCell>Expires</TableHeadCell>
          <TableHeadCell>
            <span className="sr-only">Actions</span>
          </TableHeadCell>
        </TableHead>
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
    );
  }
  return (
    <div className={`mt-6 rounded-xl border ${card}`}>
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
                <TokenCard actions={actions} key={token.id} live={false} now={now} token={token} />
              ))}
            </ul>
          ) : null}
        </>
      )}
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
 * 3. The tokens (`TokenList`): a table of one line per token where it fits, and a card of three
 *    lines per token below that width.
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
