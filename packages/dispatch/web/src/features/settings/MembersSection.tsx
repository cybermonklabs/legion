import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { membersQuery, whoAmIDetailsQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Member } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { heldField, heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { TableCell, TableHeadCell, TableRow } from "../../components/TableShell";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { borderDefault, secondaryButtonCompact } from "../../theme/shell-classes";
import { ConfirmDialog } from "../project/ConfirmDialog";
import { isConflict } from "../writes/conflicts";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { settingsFieldLabel, settingsMonoInput } from "./classes";
import { SettingsTableSection } from "./SettingsTableSection";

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

/**
 * Member rows group email, kind, sign-in status, passkey count, then actions. Below the table,
 * a link answer groups its email, link, lapse time, then Copy and Close; forms group fields
 * before their submit action. Each action group wraps as a whole.
 */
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
      // Saved with no answer to give: the store reads every query again.
      if (saved !== null) {
        replaceQueryData<Member[]>(queryClient, query.queryKey, (rows = []) =>
          [...rows.filter((row) => row.email !== saved.email), saved].sort((a, b) =>
            a.email < b.email ? -1 : 1
          )
        );
      }
      if (input.registering) setEmail("");
    },
  });
  const [invitedEmail, setInvitedEmail] = useState("");
  const invitedAddress = invitedEmail.trim().toLowerCase();
  const [confirmDelete, setConfirmDelete] = useState<string>();
  const linkForm = useRef<HTMLFormElement>(null);
  const guard = useSubmitGuard();
  const id = useId();
  const linkKey = useMemo(() => ["member-passkey-link", id], [id]);
  const link = useKeyedWrite({
    gcTime: 0,
    inline: true,
    mutationKey: linkKey,
    label: (email: string) => `Passkey link for ${email}`,
    method: "POST",
    write: (email, bounds) => api.createPasskeyLink(email, bounds),
    onSettled: () => guard.release(),
  });
  const { reset: resetLink, forgetUnanswered } = link;
  const discardLink = useCallback(() => {
    resetLink();
    forgetUnanswered();
    // The answer is a credential. Detach the observer and remove even a still-out mutation:
    // leaving must not let its later answer put the link back in the mutation cache.
    const cache = queryClient.getMutationCache();
    for (const mutation of cache.findAll({ exact: true, mutationKey: linkKey })) {
      cache.remove(mutation);
    }
  }, [queryClient, linkKey, resetLink, forgetUnanswered]);
  useEffect(() => discardLink, [discardLink]);
  const deletion = useKeyedWrite({
    inline: true,
    label: (email: string) => `Delete passkeys for ${email}`,
    method: "DELETE",
    write: (email, bounds) => api.deletePasskeys(email, bounds),
    onSettled: () => guard.release(),
    onSuccess: (_answer, email) => {
      replaceQueryData<Member[]>(queryClient, query.queryKey, (rows = []) =>
        rows.map((row) => (row.email === email ? { ...row, passkeys: 0 } : row))
      );
      void queryClient.invalidateQueries({ queryKey: ["project-access"] });
    },
  });
  const held = link.isPending || deletion.isPending;
  const makeLink = (email: string) => {
    guard.guard(() => {
      discardLink();
      link.mutate(email);
    });
  };
  const refusalFor = (email: string): ReactNode => (
    <>
      {link.isError && link.variables === email ? (
        <QueryError message={apiErrorMessage(link.error, "Could not make the passkey link.")} />
      ) : null}
      {deletion.isError && deletion.variables === email ? (
        <QueryError message={apiErrorMessage(deletion.error, "Could not delete the passkeys.")} />
      ) : null}
    </>
  );
  return (
    <SettingsTableSection
      actions
      columns={["Email", "Kind", "Sign-in status", "Passkeys"]}
      description="Change who is a full or limited member, or register someone before their first sign-in."
      empty="No members yet."
      heading="Members"
      headingId={MEMBERS_HEADING_ID}
      label="Member kinds"
      noun="members"
      query={members}
      row={(member) => (
        <TableRow key={member.email}>
          <TableHeadCell scope="row">{member.email}</TableHeadCell>
          <TableCell>
            <MemberKindSelect
              disabled={save.isPending}
              label={`Member kind for ${member.email}`}
              onChange={(kind) => save.mutate({ email: member.email, kind })}
              value={member.member_kind}
            />
          </TableCell>
          <TableCell>{member.signed_in ? "Signed in" : "Not signed in yet"}</TableCell>
          <TableCell>{member.passkeys}</TableCell>
          <TableCell>
            <div className="flex flex-wrap items-center gap-2">
              <button
                className={secondaryButtonCompact}
                {...heldPress(held, () => makeLink(member.email))}
                type="button"
              >
                Passkey link
              </button>
              {member.passkeys > 0 ? (
                <button
                  className={secondaryButtonCompact}
                  {...heldPress(held, () => setConfirmDelete(member.email))}
                  type="button"
                >
                  Delete passkeys
                </button>
              ) : null}
            </div>
            {refusalFor(member.email)}
          </TableCell>
        </TableRow>
      )}
    >
      {save.isError ? (
        <QueryError
          message={
            stoppedNote(save, "the member change", "saved") ??
            apiErrorMessage(save.error, "Couldn't save the member change.")
          }
          onRetry={isConflict(save.error) ? undefined : save.retry}
          retrying={save.isPending}
        />
      ) : null}
      {link.unanswered === undefined ? null : (
        <p className="mt-4 text-sm" role="status">
          A link was made but its answer was lost. A new link ends it.
        </p>
      )}
      {link.data == null ? null : (
        <div className="mt-4 min-w-0 space-y-3 [overflow-wrap:anywhere]" role="status">
          <p>Passkey link for {link.variables}</p>
          <code className="block min-w-0 select-text [overflow-wrap:anywhere]">
            {link.data.link}
          </code>
          <p>
            Lapses{" "}
            <time dateTime={link.data.expires_at}>
              {new Date(link.data.expires_at).toLocaleString()}
            </time>
          </p>
          <div className="flex flex-wrap items-center gap-3">
            <CopyButton
              key={link.data.link}
              label="Copy"
              value={link.data.link}
              what="passkey link"
            >
              Copy
            </CopyButton>
            <button className={secondaryButtonCompact} onClick={discardLink} type="button">
              Close
            </button>
          </div>
        </div>
      )}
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
      <form
        className="mt-4 flex flex-wrap items-end gap-3"
        ref={linkForm}
        onSubmit={(event) => {
          event.preventDefault();
          if (invitedAddress !== "") makeLink(invitedAddress);
        }}
      >
        <label className={`min-w-0 flex-1 basis-48 ${settingsFieldLabel}`}>
          Invited email
          <input
            className={`min-h-11 ${settingsMonoInput}`}
            {...heldField(held)}
            onChange={(event) => setInvitedEmail(event.target.value)}
            required
            type="email"
            value={invitedEmail}
          />
        </label>
        <button
          className={secondaryButtonCompact}
          {...heldPress(held, () => linkForm.current?.requestSubmit())}
          type="button"
        >
          Passkey link
        </button>
        <div className="w-full">{refusalFor(invitedAddress)}</div>
      </form>
      {confirmDelete === undefined ? null : (
        <ConfirmDialog
          title="Delete passkeys?"
          body={
            <span className="[overflow-wrap:anywhere]">
              Delete every passkey for {confirmDelete} and end their browser sessions?
            </span>
          }
          confirmLabel="Delete passkeys"
          onCancel={() => setConfirmDelete(undefined)}
          onConfirm={() => {
            guard.guard(() => {
              deletion.mutate(confirmDelete);
              setConfirmDelete(undefined);
            });
          }}
        />
      )}
    </SettingsTableSection>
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
