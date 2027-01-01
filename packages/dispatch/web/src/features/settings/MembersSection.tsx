import {
  Icon,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";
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
import { stoppedWriteNote } from "../writes/keyed-write";
import { endedStopped, useKeyedWrite } from "../writes/useKeyedWrite";

const pageSize = 100;

const MEMBER_KINDS: Readonly<Record<Member["member_kind"], string>> = {
  full: "Full member",
  restricted: "Limited member",
};

function MemberKind({
  held,
  member,
  onPick,
}: {
  readonly held: boolean;
  readonly member: Member;
  readonly onPick: (kind: Member["member_kind"]) => void;
}): ReactNode {
  const label = `Member kind for ${member.email}`;
  return (
    <Select<Member["member_kind"]>
      items={MEMBER_KINDS}
      onValueChange={(kind) => {
        if (kind === null || kind === member.member_kind) return;
        onPick(kind);
      }}
      readOnly={held}
      value={member.member_kind}
    >
      <SelectTrigger aria-disabled={held || undefined} aria-label={label} sizing="content">
        <SelectValue />
        <Icon name="chevron-down" />
      </SelectTrigger>
      <SelectPopup align="start" aria-label={label}>
        <SelectItem value="full">{MEMBER_KINDS.full}</SelectItem>
        <SelectItem value="restricted">{MEMBER_KINDS.restricted}</SelectItem>
      </SelectPopup>
    </Select>
  );
}

export function MembersSection(): ReactNode {
  const queryClient = useQueryClient();
  const [laterPages, setLaterPages] = useState<readonly string[]>([]);
  const query = membersQuery(pageSize, laterPages.at(-1));
  const members = useQuery({
    ...query,
    placeholderData: keepPreviousData,
  });
  const save = useKeyedWrite({
    inline: true,
    label: (input: { email: string; kind: Member["member_kind"] }) =>
      `Member kind for ${input.email}`,
    method: "PATCH",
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
  if (members.isPending || isNotOfferedYet(members.error)) return null;
  const page = members.data;
  const items = page?.items ?? [];
  const next = page?.next ?? null;
  const busy = save.isPending || members.isPlaceholderData;
  const unread = members.isError
    ? apiErrorMessage(members.error, "Could not load members.")
    : undefined;
  const held = busy || members.isError;
  return (
    <section aria-labelledby="members-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="members-heading">
        Members
      </h2>
      {unread === undefined ? null : (
        <QueryError
          message={unread}
          onRetry={() => members.refetch()}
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
                    <MemberKind
                      held={held}
                      member={member}
                      onPick={(kind) => save.mutate({ email: member.email, kind })}
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </TableShell>
          {laterPages.length > 0 || next !== null ? (
            <div
              className={`mt-2 flex flex-wrap items-center gap-2 text-sm ${textSecondaryOnCanvas}`}
            >
              <StepButton
                onClick={() => setLaterPages(laterPages.slice(0, -1))}
                pending={busy}
                refused={
                  unread ?? (laterPages.length === 0 ? "This is the first page." : undefined)
                }
              >
                Previous members
              </StepButton>
              <span>Page {laterPages.length + 1}</span>
              <StepButton
                onClick={() => {
                  if (next !== null) setLaterPages([...laterPages, next]);
                }}
                pending={busy}
                refused={unread ?? (next === null ? "This is the last page." : undefined)}
              >
                Next members
              </StepButton>
            </div>
          ) : null}
        </>
      )}
      {save.isError ? (
        <QueryError
          message={
            endedStopped(save)
              ? stoppedWriteNote("the member change", "saved", {
                  anew: "Picking a kind again is a new write, so check first that nobody has made a newer change.",
                  stopped: save.error,
                })
              : save.error instanceof ApiError &&
                  save.error.code === "RESTRICTED_MEMBER_UNAVAILABLE"
                ? `Limited members are not available yet. ${save.variables?.email ?? "This person"} is still a full member.`
                : apiErrorMessage(save.error, "Could not change the member kind.")
          }
        />
      ) : null}
    </section>
  );
}
