import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { membersQuery, whoAmIDetailsQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Member } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import {
  borderDefault,
  secondaryButtonCompact,
  textMutedOnCanvas,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/classes";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import {
  settingsFieldLabel,
  settingsMonoInput,
  settingsTableHead,
  settingsTableRow,
  settingsTableWrapper,
} from "./classes";

export const MEMBERS_HEADING_ID = "members-heading";
type MemberKind = Member["member_kind"];
const kindNames = { full: "Full member", limited: "Limited member" } satisfies Record<
  MemberKind,
  string
>;

/** Dispatch only serves the membership list and edits to administrators. */
export function MembersSection(): ReactNode {
  const identity = useQuery(whoAmIDetailsQuery()).data;
  if (identity?.kind !== "user" || identity.admin !== true) return null;
  return <MembersForAdmin />;
}

/** Lists members first and puts the pre-registration form underneath. */
function MembersForAdmin(): ReactNode {
  const queryClient = useQueryClient();
  const query = membersQuery();
  const members = useQuery(query);
  const [email, setEmail] = useState("");
  const [kind, setKind] = useState<MemberKind>("limited");
  const [duplicate, setDuplicate] = useState(false);
  const save = useKeyedWrite({
    inline: true,
    label: (input: { email: string; kind: MemberKind; registering?: boolean }) =>
      `Member kind for ${input.email}`,
    method: "PUT",
    write: (input, bounds) => api.putMember(input.email, { member_kind: input.kind }, bounds),
    onSuccess: (saved, input) => {
      if (saved === null) {
        void queryClient.invalidateQueries({ queryKey: query.queryKey });
      } else {
        replaceQueryData<Member[]>(queryClient, query.queryKey, (rows = []) =>
          [...rows.filter((row) => row.email !== saved.email), saved].sort((a, b) =>
            a.email < b.email ? -1 : 1
          )
        );
      }
      if (input.registering) setEmail("");
    },
  });
  return (
    <section aria-labelledby={MEMBERS_HEADING_ID}>
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id={MEMBERS_HEADING_ID}>
        Members
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        Change who is a full or limited member, or register someone before their first sign-in.
      </p>
      {members.isPending ? <p className={`mt-6 ${textMutedOnCanvas}`}>Loading members…</p> : null}
      {members.isError ? (
        <QueryError
          message={apiErrorMessage(members.error, "Couldn't load members.")}
          onRetry={() => void members.refetch()}
          retrying={members.isFetching}
        />
      ) : null}
      {members.isSuccess ? (
        <div className={settingsTableWrapper}>
          <table className="w-full text-left text-sm">
            <thead className={settingsTableHead}>
              <tr>
                <th className="p-3" scope="col">
                  Email
                </th>
                <th className="p-3" scope="col">
                  Kind
                </th>
                <th className="p-3" scope="col">
                  Sign-in status
                </th>
              </tr>
            </thead>
            <tbody>
              {members.data.length === 0 ? (
                <tr>
                  <td className="p-3" colSpan={3}>
                    No members yet.
                  </td>
                </tr>
              ) : (
                members.data.map((member) => (
                  <tr className={settingsTableRow} key={member.email}>
                    <th className="p-3 [overflow-wrap:anywhere]" scope="row">
                      {member.email}
                    </th>
                    <td className="p-3">
                      <MemberKindSelect
                        disabled={save.isPending}
                        label={`Member kind for ${member.email}`}
                        onChange={(kind) => save.mutate({ email: member.email, kind })}
                        value={member.member_kind}
                      />
                    </td>
                    <td className="p-3">{member.signed_in ? "Signed in" : "Not signed in yet"}</td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      ) : null}
      {save.isError ? (
        <QueryError
          message={
            stoppedNote(save, "the member change", "saved") ??
            apiErrorMessage(save.error, "Couldn't save the member change.")
          }
          onRetry={save.retry}
          retrying={save.isPending}
        />
      ) : null}
      <form
        className={`mt-6 flex flex-wrap items-end gap-3 rounded-xl border p-4 ${borderDefault}`}
        onSubmit={(event) => {
          event.preventDefault();
          if (!members.isSuccess || save.isPending) return;
          const address = email.trim().toLowerCase();
          if (members.data.some((member) => member.email === address)) {
            setDuplicate(true);
            return;
          }
          save.mutate({ email: address, kind, registering: true });
        }}
      >
        <label className={`flex-1 basis-48 ${settingsFieldLabel}`}>
          Email to pre-register
          <input
            className={`min-h-11 ${settingsMonoInput}`}
            disabled={save.isPending}
            onChange={(event) => {
              setEmail(event.target.value);
              setDuplicate(false);
            }}
            required
            type="email"
            value={email}
          />
        </label>
        <label className={settingsFieldLabel} htmlFor="pre-register-member-kind">
          Kind
          <MemberKindSelect
            disabled={save.isPending}
            id="pre-register-member-kind"
            onChange={setKind}
            value={kind}
          />
        </label>
        <button
          className={secondaryButtonCompact}
          disabled={!members.isSuccess || save.isPending}
          type="submit"
        >
          Pre-register member
        </button>
        {duplicate ? (
          <div className="w-full">
            <QueryError message="This email is already registered. Change its kind in the list." />
          </div>
        ) : null}
      </form>
    </section>
  );
}

/** The row and registration form offer the same two member kinds. */
function MemberKindSelect({
  disabled,
  id,
  label,
  onChange,
  value,
}: {
  disabled: boolean;
  id?: string;
  label?: string;
  onChange: (kind: MemberKind) => void;
  value: MemberKind;
}): ReactNode {
  return (
    <select
      aria-label={label}
      className={`min-h-11 ${settingsMonoInput}`}
      disabled={disabled}
      id={id}
      onChange={(event) => onChange(event.target.value === "full" ? "full" : "limited")}
      value={value}
    >
      <option value="full">{kindNames.full}</option>
      <option value="limited">{kindNames.limited}</option>
    </select>
  );
}
