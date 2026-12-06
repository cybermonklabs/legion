import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useState } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { accessGroupsQuery, whoAmIDetailsQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { AccessGroup } from "../../api/types";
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
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  secondaryButtonCompact,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { type KeyedWriteResult, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { settingsFieldLabel, settingsMonoInput } from "./classes";

export const GROUPS_HEADING_ID = "groups-heading";

// The browser's pattern attribute uses the Unicode sets flag, which requires an escaped dash.
const namePattern = "[a-z0-9][a-z0-9._\\-]{0,62}";
// The whole value against namePattern, as the field's pattern attribute applies it.
const validName = new RegExp(`^(?:${namePattern})$`);
const nameHint =
  "Use 1–63 lowercase letters, digits, dots, underscores or dashes. Start with a letter or digit.";
const inputClass = `min-h-11 w-full ${settingsMonoInput}`;

type GroupChange =
  | { name: string; members: string[]; owner?: string }
  | { name: string; members?: never };

/** The group list contains member emails, which Dispatch only serves to full members. */
export function GroupsSection(): ReactNode {
  const identity = useQuery(whoAmIDetailsQuery()).data;
  if (identity?.kind !== "user" || identity.member_kind !== "full") return null;
  return <GroupsForFullMember login={identity.login} />;
}

/** Updates the shared group list used by Settings and the project Access tab. */
function useGroupWrite(onSaved: () => void) {
  const queryClient = useQueryClient();
  const { queryKey } = accessGroupsQuery();
  return useKeyedWrite<AccessGroup | undefined, GroupChange>({
    inline: true,
    label: ({ name }) => `Access group ${name}`,
    method: ({ members }) => (members === undefined ? "DELETE" : "PUT"),
    write: ({ name, members, ...change }, bounds) =>
      members === undefined
        ? api.deleteAccessGroup(name, bounds)
        : api.putAccessGroup(name, { members, ...change }, bounds),
    onSuccess: (saved, { name, members }) => {
      // Saved with no answer to give: the store reads every query again.
      if (saved !== null) {
        replaceQueryData<AccessGroup[]>(queryClient, queryKey, (rows = []) => {
          const otherGroups = rows.filter((row) => row.name !== name);
          return saved === undefined
            ? otherGroups
            : [...otherGroups, saved].sort((a, b) => (a.name < b.name ? -1 : 1));
        });
        if (members === undefined)
          void queryClient.invalidateQueries({ queryKey: ["project-access"] });
      }
      onSaved();
    },
  });
}

function GroupRefusal({
  write,
}: {
  write: KeyedWriteResult<AccessGroup | undefined, GroupChange, unknown>;
}): ReactNode {
  if (!write.isError) return null;
  return (
    <QueryError
      message={
        stoppedNote(write, "the group change", "saved") ??
        apiErrorMessage(write.error, "Couldn't save the group change.")
      }
      onRetry={write.retry}
      retrying={write.isPending}
    />
  );
}

/** A members field takes email addresses separated by commas, spaces or lines. */
function memberEmails(text: string): string[] {
  return [
    ...new Set(
      text
        .toLowerCase()
        .split(/[\s,]+/)
        .filter(Boolean)
    ),
  ];
}

/** Shows the group list followed by the form to create a group. */
function GroupsForFullMember({ login }: { login: string }): ReactNode {
  const groups = useQuery(accessGroupsQuery());
  const [name, setName] = useState("");
  const [members, setMembers] = useState("");
  const [refusal, setRefusal] = useState("");
  const create = useGroupWrite(() => {
    setName("");
    setMembers("");
  });
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!groups.isSuccess || create.isPending) return;
    if (!validName.test(name)) {
      setRefusal(nameHint);
    } else if (groups.data.some((group) => group.name === name)) {
      setRefusal(`A group named ${name} already exists. Its owner can edit it in the list.`);
    } else {
      setRefusal("");
      create.mutate({ name, members: memberEmails(members) });
    }
  };

  return (
    <section aria-labelledby={GROUPS_HEADING_ID}>
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id={GROUPS_HEADING_ID}>
        Groups
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        A group is a named list of people you can add to a project's access list.
      </p>
      {groups.isPending ? <p className={`mt-6 ${textMutedOnCanvas}`}>Loading groups…</p> : null}
      {groups.isError ? (
        <QueryError
          message={apiErrorMessage(groups.error, "Couldn't load groups.")}
          onRetry={() => void groups.refetch()}
          retrying={groups.isFetching}
        />
      ) : null}
      {groups.isSuccess ? (
        <TableShell className="mt-6" holdsControls label="Access groups">
          <TableHead>
            <TableHeadCell>Name</TableHeadCell>
            <TableHeadCell>Owner</TableHeadCell>
            <TableHeadCell>Members</TableHeadCell>
            <TableHeadCell>
              <span className="sr-only">Actions</span>
            </TableHeadCell>
          </TableHead>
          <TableBody>
            {groups.data.length === 0 ? (
              <TableEmpty colSpan={4}>No groups yet.</TableEmpty>
            ) : (
              groups.data.map((group) => (
                <GroupRow group={group} key={group.name} owned={group.owner === login} />
              ))
            )}
          </TableBody>
        </TableShell>
      ) : null}
      <form className={`mt-6 space-y-3 rounded-xl border p-4 ${borderDefault}`} onSubmit={submit}>
        <label className={settingsFieldLabel}>
          Group name
          <input
            className={inputClass}
            disabled={create.isPending}
            onChange={(event) => {
              setName(event.target.value);
              setRefusal("");
              create.reset();
            }}
            pattern={namePattern}
            required
            title={nameHint}
            value={name}
          />
        </label>
        <label className={settingsFieldLabel}>
          Member emails (separate with commas or lines)
          <textarea
            className={inputClass}
            data-access-group-create-members=""
            disabled={create.isPending}
            onChange={(event) => {
              setMembers(event.target.value);
              create.reset();
            }}
            rows={2}
            value={members}
          />
        </label>
        <button
          className={secondaryButtonCompact}
          disabled={!groups.isSuccess || create.isPending}
          type="submit"
        >
          New group
        </button>
        {refusal ? <QueryError message={refusal} /> : null}
        <GroupRefusal write={create} />
      </form>
    </section>
  );
}

/** A row shows name, owner and members, then the owner's edit, transfer and delete controls. */
function GroupRow({ group, owned }: { group: AccessGroup; owned: boolean }): ReactNode {
  const [editing, setEditing] = useState<"members" | "owner" | "delete">();
  const [draft, setDraft] = useState("");
  const write = useGroupWrite(() => setEditing(undefined));
  const members = group.members ?? [];
  const notSignedIn = new Set(group.not_signed_in ?? []);
  const startEditing = (next: typeof editing) => {
    write.reset();
    setDraft(next === "members" ? members.join("\n") : "");
    setEditing(next);
  };

  return (
    <TableRow>
      <TableHeadCell scope="row">{group.name}</TableHeadCell>
      <TableCell top wrap="words">
        {group.owner}
      </TableCell>
      <TableCell top wrap="words">
        {members.length === 0 ? (
          "No members"
        ) : (
          <ul>
            {members.map((email) => (
              <li key={email}>
                {email}
                {notSignedIn.has(email) ? " (not signed in yet)" : ""}
              </li>
            ))}
          </ul>
        )}
      </TableCell>
      <TableCell top>
        {owned ? (
          <>
            <div className="flex flex-wrap gap-2">
              <button
                className={secondaryButtonCompact}
                disabled={write.isPending}
                onClick={() => startEditing("members")}
                type="button"
              >
                Edit members
              </button>
              <button
                className={secondaryButtonCompact}
                disabled={write.isPending}
                onClick={() => startEditing("owner")}
                type="button"
              >
                Transfer ownership
              </button>
              <button
                className={secondaryButtonCompact}
                disabled={write.isPending}
                onClick={() => startEditing("delete")}
                type="button"
              >
                Delete
              </button>
            </div>
            {editing === "members" || editing === "owner" ? (
              <form
                className="mt-2 space-y-2"
                onSubmit={(event) => {
                  event.preventDefault();
                  if (write.isPending) return;
                  write.mutate(
                    editing === "members"
                      ? { name: group.name, members: memberEmails(draft) }
                      : { name: group.name, members, owner: draft.trim() }
                  );
                }}
              >
                {editing === "members" ? (
                  <label className={settingsFieldLabel}>
                    Member emails for {group.name}
                    <textarea
                      className={inputClass}
                      data-access-group-edit-members=""
                      disabled={write.isPending}
                      onChange={(event) => {
                        setDraft(event.target.value);
                        write.reset();
                      }}
                      rows={2}
                      value={draft}
                    />
                  </label>
                ) : (
                  <label className={settingsFieldLabel}>
                    New owner email for {group.name}
                    <input
                      className={inputClass}
                      disabled={write.isPending}
                      onChange={(event) => {
                        setDraft(event.target.value);
                        write.reset();
                      }}
                      required
                      type="email"
                      value={draft}
                    />
                  </label>
                )}
                <div className="flex flex-wrap gap-2">
                  <button
                    className={secondaryButtonCompact}
                    disabled={write.isPending}
                    type="submit"
                  >
                    {editing === "members" ? "Save members" : "Transfer group"}
                  </button>
                  <button
                    className={secondaryButtonCompact}
                    disabled={write.isPending}
                    onClick={() => startEditing(undefined)}
                    type="button"
                  >
                    Cancel
                  </button>
                </div>
              </form>
            ) : null}
            {editing === "delete" ? (
              <ConfirmDialog
                title={`Delete ${group.name}?`}
                body="This removes the group from every project access list that names it."
                confirmLabel="Delete group"
                onCancel={() => startEditing(undefined)}
                onConfirm={() => {
                  setEditing(undefined);
                  write.mutate({ name: group.name });
                }}
              />
            ) : null}
            <GroupRefusal write={write} />
          </>
        ) : null}
      </TableCell>
    </TableRow>
  );
}
