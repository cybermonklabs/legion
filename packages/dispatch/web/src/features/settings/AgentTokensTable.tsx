import type { AgentToken } from "@legion/contracts/dispatch-api-v2";
import { Fragment, type ReactNode } from "react";
import { PLUS_GLYPH } from "../../components/bar-look";
import {
  FactCell,
  ListTable,
  type ListTableKind,
  type ListTableRead,
  listTable,
  NameCell,
  type RowAct,
} from "../../components/ListTable";
import { FixedTimestamp, Timestamp } from "../../components/list/age";
import { useAddressParams, useAddressUpdate } from "../../lib/page-address";
import { inlineWarningText } from "../../theme/classes";
import { revokerOf, tokenPrefix } from "./AgentTokenDialogs";
import { daysLeftLabel, expiryState, fullDate, readExpiry } from "./agent-token-expiry";
import { heldScopes, SCOPE_LABELS } from "./agent-token-scopes";

export function isLive(token: AgentToken, now: number): boolean {
  return token.revoked_at === null && expiryState(token.expires_at, now) !== "expired";
}

interface TokenLine {
  readonly now: number;
  readonly person: string | undefined;
  readonly token: AgentToken;
}

function permissionsOf({ token }: TokenLine): string[] {
  const held = heldScopes(token.scopes).map((scope) => SCOPE_LABELS[scope]);
  return held.length === 0 ? ["No permissions"] : held;
}

function endOf({ now, person, token }: TokenLine, among: "cells" | "facts"): ReactNode {
  const word = (words: string) => (among === "cells" ? words : words.toLowerCase());
  if (token.revoked_at !== null) {
    const at = new Date(token.revoked_at);
    const by = revokerOf(token, person);
    return (
      <span key="end" title={`Revoked ${at.toLocaleString()}${by.words}`}>
        {word("Revoked")} <FixedTimestamp at={token.revoked_at}>{fullDate(at)}</FixedTimestamp>
        {by.another ? by.words : null}
      </span>
    );
  }
  const at = readExpiry(token.expires_at);
  if (at === undefined) return null;
  const state = expiryState(token.expires_at, now);
  const time = (words: string) => (
    <FixedTimestamp
      at={token.expires_at}
      className={state === "soon" ? inlineWarningText : undefined}
      title={at.toLocaleString()}
    >
      {words}
    </FixedTimestamp>
  );
  if (state === "expired") {
    return (
      <Fragment key="end">
        {word("Expired")} {time(fullDate(at))}
      </Fragment>
    );
  }
  const left = time(daysLeftLabel(at, now));
  return among === "cells" ? left : <Fragment key="end">expires {left}</Fragment>;
}

const ACTS = 128;
const END = 104;

function tokenTable(end: "Ended" | "Expires"): ListTableKind<TokenLine> {
  const acts = end === "Ended" ? 0 : ACTS;
  return listTable<TokenLine>({
    acts,
    address: { prefix: "tokens", sorting: [{ desc: true, id: "used" }] },
    columns: [
      {
        by: ({ token }) => token.name.toLowerCase(),
        cell: ({ row: { original: line } }) => (
          <NameCell
            facts={[
              permissionsOf(line).join(", "),
              line.token.last_used_at === null ? (
                "never used"
              ) : (
                <Fragment key="used">
                  used <Timestamp at={line.token.last_used_at} />
                </Fragment>
              ),
              endOf(line, "facts"),
              tokenPrefix(line.token),
            ]}
            name={line.token.name}
          />
        ),
        header: "Name",
        id: "name",
        min: 136,
        pinned: true,
        size: 254,
        text: ({ token }) => token.name,
      },
      {
        cell: ({ row }) => <FactCell>{tokenPrefix(row.original.token)}</FactCell>,
        header: "Token",
        id: "start",
        min: 108,
        size: 128,
      },
      {
        cell: ({ row }) => <FactCell>{permissionsOf(row.original).join(", ")}</FactCell>,
        header: "Permissions",
        id: "permissions",
        leaves: 180,
        min: 136,
        size: 400,
        values: permissionsOf,
        wrap: true,
      },
      {
        by: ({ token }) => token.last_used_at ?? "",
        cell: ({
          row: {
            original: { token },
          },
        }) => (
          <FactCell>
            {token.last_used_at === null ? "Never" : <Timestamp at={token.last_used_at} />}
          </FactCell>
        ),
        header: "Last used",
        id: "used",
        min: 108,
        size: 120,
      },
      {
        by: ({ token }) => token.revoked_at ?? token.expires_at ?? "",
        cell: ({ row }) => <FactCell>{endOf(row.original, "cells")}</FactCell>,
        header: end,
        id: "expires",
        min: 100,
        size: END + ACTS - acts,
        wrap: true,
      },
    ],
    fills: "name",
    getRowId: ({ token }) => token.id,
    id: "tokens",
    many: "tokens",
    matches: (line, search) =>
      [line.token.name, tokenPrefix(line.token), ...permissionsOf(line)]
        .join(" ")
        .toLowerCase()
        .includes(search.trim().toLowerCase()),
    one: "token",
  });
}

const LIVE = tokenTable("Expires");
const ENDED = tokenTable("Ended");

const SHOW = "tokens.show";

export interface TokenActions {
  readonly edit: (token: AgentToken, opener: HTMLElement) => void;
  readonly make: () => void;
  readonly revoke: (token: AgentToken) => void;
  readonly revoking: boolean;
}

function actsOf(token: AgentToken, actions: TokenActions, link: string): readonly RowAct[] {
  return [
    {
      attributes: { "data-edit-token": token.id, [link]: "" },
      label: "Edit",
      name: `Edit ${token.name}`,
      onPress: (opener) => actions.edit(token, opener),
    },
    {
      label: "Revoke",
      name: `Revoke ${token.name}`,
      onPress: () => actions.revoke(token),
      pending: actions.revoking,
    },
  ];
}

export function AgentTokensTable({
  actions,
  now,
  person,
  read,
  tokens,
}: {
  readonly actions: TokenActions;
  readonly now: number;
  readonly person: string | undefined;
  readonly read: ListTableRead;
  readonly tokens: readonly AgentToken[] | undefined;
}): ReactNode {
  const ended = useAddressParams().get(SHOW) === "ended";
  const update = useAddressUpdate();
  const kind = ended ? ENDED : LIVE;
  const rows = tokens
    ?.filter((token) => isLive(token, now) !== ended)
    .map((token) => ({ now, person, token }));
  const none = ended
    ? "No ended tokens."
    : tokens?.length === 0
      ? "No agent tokens yet."
      : "No live tokens.";
  return (
    <ListTable
      actions={[{ icon: PLUS_GLYPH, label: "New token", onPress: actions.make }]}
      acts={ended ? undefined : ({ token }) => actsOf(token, actions, kind.names.linkAttribute)}
      empty={rows?.length === 0 ? none : "No tokens match."}
      kind={kind}
      label="Tokens"
      read={read}
      rowLabel={({ token }) => token.name}
      rows={rows}
      segments={{
        label: "Which tokens",
        onChange: (next) =>
          update((params) => {
            params.delete("tokens.page");
            if (next === "ended") params.set(SHOW, next);
            else params.delete(SHOW);
            return params;
          }),
        parts: [
          { label: "Live", value: "live" },
          { label: "Ended", value: "ended" },
        ],
        value: ended ? "ended" : "live",
      }}
    />
  );
}
