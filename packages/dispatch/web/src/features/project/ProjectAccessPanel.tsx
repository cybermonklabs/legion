import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useState } from "react";
import { Link } from "react-router-dom";

import { api, apiErrorMessage, type WriteBounds, type WriteMethod } from "../../api/client";
import {
  accessGroupsQuery,
  projectAccessQuery,
  projectAccessTokensQuery,
  whoAmIDetailsQuery,
} from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { AccessGroup, ProjectAccess, ProjectAgentToken } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import {
  switchOffBg,
  switchOnBg,
  switchThumbBg,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  secondaryButtonCompact,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { Timestamp } from "../refs/Timestamp";
import { GROUPS_HEADING_ID } from "../settings/GroupsSection";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { ConfirmDialog } from "./ConfirmDialog";

type AccessChange =
  | { kind: "add-person" | "remove-person"; email: string }
  | { kind: "add-group" | "remove-group"; name: string }
  | { kind: "transfer"; email: string }
  | { kind: "revoke"; token: ProjectAgentToken };

type ConfirmedChange = Extract<AccessChange, { kind: "transfer" | "revoke" }>;

const methods: Record<AccessChange["kind"], WriteMethod> = {
  "add-group": "PUT",
  "add-person": "PUT",
  "remove-group": "DELETE",
  "remove-person": "DELETE",
  revoke: "DELETE",
  transfer: "PATCH",
};

/** Sends the exact operation the owner chose, with the bounds of that press. */
function writeAccess(project: string, change: AccessChange, bounds: WriteBounds) {
  switch (change.kind) {
    case "add-person":
      return api.addProjectAccessPerson(project, change.email, bounds);
    case "remove-person":
      return api.removeProjectAccessPerson(project, change.email, bounds);
    case "add-group":
      return api.addProjectAccessGroup(project, change.name, bounds);
    case "remove-group":
      return api.removeProjectAccessGroup(project, change.name, bounds);
    case "transfer":
      return api.patchProjectAccess(project, { owner: change.email }, bounds);
    case "revoke":
      return api.revokeProjectAccessToken(project, change.token.id, bounds);
  }
}

const fieldClass = `min-h-11 w-full min-w-0 rounded-md border px-3 py-2 text-sm disabled:cursor-not-allowed md:min-h-9 ${inputClasses(false)} ${textPrimaryOnSurface}`;
const formClass = "flex flex-wrap items-end gap-2";
const labelClass = `grid min-w-0 flex-1 basis-48 gap-1 text-sm font-medium ${textSecondaryOnCanvas}`;
const headingClass = `text-[15px] font-semibold ${textPrimaryOnCanvas}`;
const listClass = `rounded-lg border ${card} ${borderDefault}`;
const rowClass = `flex flex-wrap items-center justify-between gap-2 border-b px-3 py-2 last:border-0 ${borderDefault}`;
const wrap = "min-w-0 [overflow-wrap:anywhere]";
const passkeyCount = (count: number) => `${count} ${count === 1 ? "passkey" : "passkeys"}`;

/** An address field and its action, in that order. The form reports only validated email input. */
function EmailAccessForm({
  action,
  disabled,
  email,
  label,
  onChange,
  onSubmit,
}: {
  action: string;
  disabled: boolean;
  email: string;
  label: string;
  onChange: (value: string) => void;
  onSubmit: (value: string) => void;
}): ReactNode {
  return (
    <form
      className={formClass}
      onSubmit={(event) => {
        event.preventDefault();
        if (!disabled && email.trim() !== "") onSubmit(email.trim());
      }}
    >
      <label className={labelClass}>
        {label}
        <input
          className={fieldClass}
          disabled={disabled}
          onChange={(event) => onChange(event.target.value)}
          required
          type="email"
          value={email}
        />
      </label>
      <button className={secondaryButtonCompact} disabled={disabled || !email.trim()} type="submit">
        {action}
      </button>
    </form>
  );
}

/** Each token row groups its name and labeled details before its revoke action. */
function TokenRow({
  disabled,
  onRevoke,
  token,
}: {
  disabled: boolean;
  onRevoke: () => void;
  token: ProjectAgentToken;
}): ReactNode {
  return (
    <li className={rowClass}>
      <div className={`${wrap} text-sm ${textPrimaryOnSurface}`}>
        <p className="font-medium">{token.name}</p>
        <dl className={`text-xs ${textSecondaryOnSurface}`}>
          <div>
            <dt className="inline">Prefix: </dt>
            <dd className="inline font-mono">{token.prefix}</dd>
          </div>
          <div>
            <dt className="inline">Person: </dt>
            <dd className="inline">{token.person}</dd>
          </div>
          <div>
            <dt className="inline">Last used: </dt>
            <dd className="inline">
              {token.last_used_at === null ? "Never used" : <Timestamp at={token.last_used_at} />}
            </dd>
          </div>
        </dl>
      </div>
      <button
        aria-label={`Revoke ${token.name} (${token.prefix})`}
        className={secondaryButtonCompact}
        disabled={disabled}
        onClick={onRevoke}
        type="button"
      >
        Revoke
      </button>
    </li>
  );
}

function GroupChoicesStatus({
  groups,
  hasChoices,
}: {
  groups: UseQueryResult<AccessGroup[]>;
  hasChoices: boolean;
}): ReactNode {
  if (groups.isPending) {
    return (
      <p className={`text-sm ${textMutedOnCanvas}`} role="status">
        Loading groups…
      </p>
    );
  }
  if (groups.isError) {
    return (
      <QueryError
        message={apiErrorMessage(groups.error, "Could not load access groups.")}
        onRetry={() => void groups.refetch()}
        retrying={groups.isFetching}
      />
    );
  }
  if (hasChoices) return null;
  return <p className={`text-sm ${textSecondaryOnCanvas}`}>No other groups to add.</p>;
}

/** Shows access to every reader. Person rows group identity and passkey count before actions. */
export function ProjectAccessPanel({ project }: { project: string }): ReactNode {
  const queryClient = useQueryClient();
  const accessQuery = projectAccessQuery(project);
  const access = useQuery(accessQuery);
  const identity = useQuery(whoAmIDetailsQuery());
  const caller = identity.isSuccess && identity.data.kind === "user" ? identity.data : undefined;
  const limited = caller?.member_kind === "limited";
  const isOwner =
    caller !== undefined && !limited && access.isSuccess && access.data.owner === caller.login;
  const groups = useQuery({ ...accessGroupsQuery(), enabled: isOwner });
  const tokensQuery = projectAccessTokensQuery(project);
  const tokens = useQuery({ ...tokensQuery, enabled: isOwner });
  const [person, setPerson] = useState("");
  const [group, setGroup] = useState("");
  const [owner, setOwner] = useState("");
  const [confirm, setConfirm] = useState<ConfirmedChange>();
  const visibilityReason = useId();
  const action = useKeyedWrite<ProjectAccess | undefined, AccessChange>({
    inline: true,
    label: () => `${project} access`,
    method: (change) => methods[change.kind],
    write: (change, bounds) => writeAccess(project, change, bounds),
    onSuccess: (saved, change) => {
      // A lost answer is not a new access record. The write store refreshes reads in that case.
      if (saved === null) return;
      if (change.kind === "revoke") {
        replaceQueryData(
          queryClient,
          tokensQuery.queryKey,
          (rows: ProjectAgentToken[] | undefined) =>
            rows?.filter((row) => row.id !== change.token.id)
        );
      } else if (saved !== undefined) {
        replaceQueryData(queryClient, accessQuery.queryKey, () => saved);
      }
      if (change.kind === "add-person") setPerson("");
      if (change.kind === "add-group") setGroup("");
      if (change.kind === "transfer") setOwner("");
    },
  });

  if (access.isError) {
    return (
      <QueryError
        message={apiErrorMessage(access.error, "Could not load project access.")}
        onRetry={() => void access.refetch()}
        retrying={access.isFetching}
      />
    );
  }
  if (access.data === undefined) {
    return (
      <p className={`text-sm ${textMutedOnCanvas}`} role="status">
        Loading project access…
      </p>
    );
  }

  const {
    owner: currentOwner,
    visibility,
    people,
    passkeys,
    groups: listedGroups,
    not_signed_in,
  } = access.data;
  const isPrivate = visibility === "private";
  const notSignedIn = new Set(not_signed_in);
  const listed = new Set(listedGroups);
  const availableGroups = isOwner
    ? (groups.data ?? []).filter(({ name }) => !listed.has(name))
    : [];
  const groupChosen = availableGroups.some(({ name }) => name === group);
  const disabled = !isOwner || action.isPending;

  const submit = (change: AccessChange) => {
    if (!disabled) action.mutate(change);
  };

  return (
    <div className="max-w-2xl space-y-5">
      <section aria-label="Project access" className="space-y-2">
        <h2 className={headingClass}>Project access</h2>
        <p className={`text-sm ${textPrimaryOnCanvas} ${wrap}`}>
          Owner: <strong>{currentOwner}</strong>
        </p>
        {identity.isError ? (
          <QueryError
            message={apiErrorMessage(
              identity.error,
              "Could not check who can edit project access."
            )}
            onRetry={() => void identity.refetch()}
            retrying={identity.isFetching}
          />
        ) : !identity.isPending && !isOwner ? (
          <p className={`text-sm ${textSecondaryOnCanvas} ${wrap}`}>
            Only {currentOwner}, the project's owner, changes who may see it.
          </p>
        ) : null}
        <div className={`flex flex-wrap items-center gap-2 text-sm ${textPrimaryOnCanvas}`}>
          <button
            aria-checked={isPrivate}
            aria-describedby={visibilityReason}
            aria-label="Private project"
            className="inline-flex min-h-11 shrink-0 items-center md:min-h-9"
            disabled
            role="switch"
            type="button"
          >
            <span
              aria-hidden
              className={`inline-flex h-5 w-9 items-center rounded-full ${isPrivate ? switchOnBg : switchOffBg}`}
            >
              <span
                className={`h-4 w-4 rounded-full ${switchThumbBg} ${isPrivate ? "translate-x-4.5" : "translate-x-0.5"}`}
              />
            </span>
          </button>
          <span>Visibility: {isPrivate ? "Private" : "Public"}</span>
        </div>
        <p className={`text-sm ${textSecondaryOnCanvas}`} id={visibilityReason}>
          Private projects are not available yet.
        </p>
      </section>

      {action.error !== null ? (
        <p className={`text-sm ${dangerText} ${wrap}`} role="alert">
          {apiErrorMessage(action.error, "Could not change project access.")}
        </p>
      ) : null}

      <section aria-label="People on the access list" className="space-y-2">
        <h2 className={headingClass}>People</h2>
        {!people?.length ? (
          <p className={`text-sm ${textSecondaryOnCanvas}`}>No people on the access list.</p>
        ) : (
          <ul className={listClass}>
            {people.map((email) => (
              <li className={rowClass} key={email}>
                <div className={`${wrap} text-sm ${textPrimaryOnSurface}`}>
                  <p>{email}</p>
                  {/* An older process's answer carries no counts while a release rolls; show none rather than a false 0. */}
                  {passkeys == null ? null : (
                    <p className={`text-xs ${textSecondaryOnSurface}`}>
                      {passkeyCount(passkeys[email] ?? 0)}
                    </p>
                  )}
                  {notSignedIn.has(email) ? (
                    <p className={`text-xs ${textSecondaryOnSurface}`}>Not signed in yet</p>
                  ) : null}
                </div>
                <button
                  aria-label={`Remove ${email}`}
                  className={secondaryButtonCompact}
                  disabled={disabled}
                  onClick={() => submit({ email, kind: "remove-person" })}
                  type="button"
                >
                  Remove
                </button>
              </li>
            ))}
          </ul>
        )}
        <EmailAccessForm
          action="Add person"
          disabled={disabled}
          email={person}
          label="Add a person"
          onChange={setPerson}
          onSubmit={(email) => submit({ email, kind: "add-person" })}
        />
      </section>

      <section aria-label="Groups on the access list" className="space-y-2">
        <h2 className={headingClass}>Groups</h2>
        {!listedGroups?.length ? (
          <p className={`text-sm ${textSecondaryOnCanvas}`}>No groups on the access list.</p>
        ) : (
          <ul className={listClass}>
            {listedGroups.map((name) => (
              <li className={rowClass} key={name}>
                <p className={`${wrap} text-sm ${textPrimaryOnSurface}`}>{name}</p>
                <button
                  aria-label={`Remove ${name}`}
                  className={secondaryButtonCompact}
                  disabled={disabled}
                  onClick={() => submit({ kind: "remove-group", name })}
                  type="button"
                >
                  Remove
                </button>
              </li>
            ))}
          </ul>
        )}
        {caller !== undefined && !limited ? (
          <>
            <form
              className={formClass}
              onSubmit={(event) => {
                event.preventDefault();
                if (groupChosen && !groups.isError) submit({ kind: "add-group", name: group });
              }}
            >
              <label className={labelClass}>
                Add a group
                <select
                  className={fieldClass}
                  disabled={disabled || groups.isError || availableGroups.length === 0}
                  onChange={(event) => setGroup(event.target.value)}
                  value={groupChosen ? group : ""}
                >
                  <option value="">Choose a group</option>
                  {availableGroups.map(({ name }) => (
                    <option key={name}>{name}</option>
                  ))}
                </select>
              </label>
              <button
                className={secondaryButtonCompact}
                disabled={disabled || !groupChosen || groups.isError}
                type="submit"
              >
                Add group
              </button>
            </form>
            {isOwner ? (
              <>
                <GroupChoicesStatus groups={groups} hasChoices={availableGroups.length > 0} />
                <Link
                  className={`text-sm underline ${textPrimaryOnCanvas}`}
                  to={`/settings#${GROUPS_HEADING_ID}`}
                >
                  Manage groups in Settings
                </Link>
              </>
            ) : null}
          </>
        ) : null}
      </section>

      <section aria-label="Ownership transfer" className="space-y-2">
        <h2 className={headingClass}>Transfer ownership</h2>
        <EmailAccessForm
          action="Transfer ownership"
          disabled={disabled}
          email={owner}
          label="Give this project to"
          onChange={setOwner}
          onSubmit={(email) => setConfirm({ email, kind: "transfer" })}
        />
      </section>

      {isOwner ? (
        <section aria-label="Personal tokens" className="space-y-2">
          <h2 className={headingClass}>Personal tokens</h2>
          {tokens.isPending ? (
            <p className={`text-sm ${textMutedOnCanvas}`} role="status">
              Loading personal tokens…
            </p>
          ) : tokens.isError ? (
            <QueryError
              message={apiErrorMessage(tokens.error, "Could not load personal tokens.")}
              onRetry={() => void tokens.refetch()}
              retrying={tokens.isFetching}
            />
          ) : tokens.data?.length ? (
            <ul className={listClass}>
              {tokens.data.map((token) => (
                <TokenRow
                  disabled={disabled}
                  key={token.id}
                  onRevoke={() => setConfirm({ kind: "revoke", token })}
                  token={token}
                />
              ))}
            </ul>
          ) : (
            <p className={`text-sm ${textSecondaryOnCanvas}`}>
              No personal tokens list this project.
            </p>
          )}
        </section>
      ) : null}

      {confirm !== undefined && !disabled ? (
        <ConfirmDialog
          body={
            confirm.kind === "transfer" ? (
              <span className={wrap}>
                {confirm.email} will be the only person who can change this project's access.
              </span>
            ) : (
              <span className={wrap}>
                Revoke {confirm.token.name} ({confirm.token.prefix}) everywhere it is used, not only
                for this project?
              </span>
            )
          }
          confirmLabel={confirm.kind === "transfer" ? "Transfer ownership" : "Revoke token"}
          onCancel={() => setConfirm(undefined)}
          onConfirm={() => {
            setConfirm(undefined);
            submit(confirm);
          }}
          title={
            confirm.kind === "transfer" ? "Transfer project ownership?" : "Revoke personal token?"
          }
        />
      ) : null}
    </div>
  );
}
