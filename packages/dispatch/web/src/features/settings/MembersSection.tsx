import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { ApiError, api, apiErrorMessage, isNotOfferedYet } from "../../api/client";
import { membersQuery, meQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Member } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { StepButton } from "../../components/StepButton";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { endedWithoutVerdict, writeFailure } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { settingsMonoInput } from "./classes";

const pageSize = 100;

export function MembersSection(): ReactNode {
  const queryClient = useQueryClient();
  const [offset, setOffset] = useState(0);
  const me = useQuery(meQuery());
  const canManageMembers = me.data?.admin === true;
  const query = membersQuery(pageSize, offset);
  const members = useQuery({
    ...query,
    enabled: canManageMembers,
    placeholderData: keepPreviousData,
  });
  const save = useKeyedWrite({
    inline: true,
    label: (input: { email: string; kind: Member["member_kind"] }) =>
      `Member kind for ${input.email}`,
    method: "PUT",
    write: (input, bounds) => api.putMember(input.email, { member_kind: input.kind }, bounds),
    onSuccess: (saved) => {
      if (saved !== null) {
        replaceQueryData<NonNullable<typeof members.data>>(queryClient, query.queryKey, (page) =>
          page === undefined
            ? page
            : {
                ...page,
                items: (page.items ?? []).map((member) =>
                  member.email === saved.email ? saved : member
                ),
              }
        );
      }
      void queryClient.invalidateQueries({ queryKey: ["members"] });
      void queryClient.invalidateQueries({ exact: true, queryKey: meQuery().queryKey });
    },
  });
  if (!canManageMembers || members.isPending || isNotOfferedYet(members.error)) return null;
  const page = members.data;
  const items = page?.items ?? [];
  const busy = save.isPending || members.isPlaceholderData;
  const unread = members.isError
    ? apiErrorMessage(members.error, "Could not load members.")
    : undefined;
  const held = busy || members.isError;
  const failure = writeFailure(
    save,
    "the member change",
    "saved",
    save.error instanceof ApiError && save.error.code === "RESTRICTED_MEMBER_UNAVAILABLE"
      ? `Limited members are not available yet. ${save.variables?.email ?? "This person"} is still a full member.`
      : apiErrorMessage(save.error, "Could not change the member kind.")
  );
  return (
    <section aria-labelledby="members-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="members-heading">
        Members
      </h2>
      {unread === undefined ? null : (
        <QueryError
          message={unread}
          onRetry={() => void members.refetch()}
          retrying={members.isFetching}
        />
      )}
      {page === undefined ? null : (
        <>
          <TableShell label="Members" className="mt-4" holdsControls={items.length > 0}>
            <TableHead>
              <TableHeadCell>Email</TableHeadCell>
              <TableHeadCell>Kind</TableHeadCell>
            </TableHead>
            <TableBody>
              {items.length === 0 ? (
                <TableEmpty colSpan={2}>No members on this page.</TableEmpty>
              ) : null}
              {items.map((member) => (
                <TableRow key={member.email}>
                  <TableHeadCell scope="row">
                    <span className="[overflow-wrap:anywhere]">{member.email}</span>
                  </TableHeadCell>
                  <TableCell>
                    <select
                      aria-label={`Member kind for ${member.email}`}
                      className={`min-h-11 ${settingsMonoInput}`}
                      aria-disabled={held || undefined}
                      onChange={(event) => {
                        if (held) return;
                        const kind = event.target.value === "restricted" ? "restricted" : "full";
                        if (kind !== member.member_kind) save.mutate({ email: member.email, kind });
                      }}
                      value={member.member_kind}
                    >
                      <option value="full">Full member</option>
                      <option value="restricted">Limited member</option>
                    </select>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </TableShell>
          {offset > 0 || page.total > page.limit ? (
            <div
              className={`mt-2 flex flex-wrap items-center gap-2 text-sm ${textSecondaryOnCanvas}`}
            >
              <StepButton
                onClick={() => setOffset(offset - pageSize)}
                pending={busy}
                refused={unread ?? (offset === 0 ? "This is the first page." : undefined)}
              >
                Previous members
              </StepButton>
              <span>Page {Math.floor(offset / pageSize) + 1}</span>
              <StepButton
                onClick={() => setOffset(offset + pageSize)}
                pending={busy}
                refused={
                  unread ??
                  (offset + page.limit >= page.total ? "This is the last page." : undefined)
                }
              >
                Next members
              </StepButton>
            </div>
          ) : null}
        </>
      )}
      {save.isError ? (
        <QueryError
          message={failure.message}
          onRetry={endedWithoutVerdict(save.error) && failure.retryable ? save.retry : undefined}
          retrying={save.isPending}
        />
      ) : null}
    </section>
  );
}
