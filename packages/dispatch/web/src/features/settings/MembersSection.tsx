import {
  Button,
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
import { type PageRead, usePageRead } from "../../api/page-error";
import { membersQuery, meQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { Member } from "../../api/types";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { useReadButton } from "../../components/read-button";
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

function MembersStep({
  busy,
  children,
  onPress,
  read,
  refused,
}: {
  readonly busy: boolean;
  readonly children: string;
  readonly onPress: () => void;
  readonly read: PageRead | undefined;
  readonly refused: string | undefined;
}): ReactNode {
  const button = useReadButton({
    held: busy || refused !== undefined,
    reads: read === undefined ? [] : [read],
    start: onPress,
    words: { busy: "Loading members…", idle: children },
  });
  return (
    <Button {...button.props} pending={busy || button.out} refused={refused}>
      {button.label}
    </Button>
  );
}

const MEMBER_KINDS: Readonly<Record<Member["member_kind"], string>> = {
  full: "Full member",
  restricted: "Limited member",
};

function MemberKind({
  held,
  member,
  onPick,
  saving,
}: {
  readonly held: boolean;
  readonly member: Member;
  readonly onPick: (kind: Member["member_kind"]) => void;
  readonly saving: boolean;
}): ReactNode {
  const label = `Member kind for ${member.email}`;
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <Select<Member["member_kind"]>
        items={MEMBER_KINDS}
        onValueChange={(kind) => {
          if (kind === null || kind === member.member_kind) return;
          onPick(kind);
        }}
        readOnly={held}
        value={member.member_kind}
      >
        <SelectTrigger
          aria-disabled={held || undefined}
          aria-label={label}
          data-acts-at-once=""
          sizing="content"
        >
          <SelectValue />
          <Icon name="chevron-down" />
        </SelectTrigger>
        <SelectPopup align="start" aria-label={label}>
          <SelectItem value="full">{MEMBER_KINDS.full}</SelectItem>
          <SelectItem value="restricted">{MEMBER_KINDS.restricted}</SelectItem>
        </SelectPopup>
      </Select>
      {saving ? (
        <span className={`text-xs ${textSecondaryOnCanvas}`} role="status">
          Saving…
        </span>
      ) : null}
    </span>
  );
}

export function MembersSection(): ReactNode {
  const queryClient = useQueryClient();
  const [{ offset, step, reading }, setPage] = useState<{
    readonly offset: number;
    readonly step?: "next" | "previous";
    readonly reading: boolean;
  }>({ offset: 0, reading: false });
  const query = membersQuery(pageSize, offset);
  const members = useQuery({
    ...query,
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
  const read = usePageRead(query.queryKey, {
    data: members.isPlaceholderData ? undefined : members.data,
    error: members.error,
    fetchStatus: members.fetchStatus,
    refetch: members.refetch,
  });
  if (reading && read.fetchStatus === "idle") setPage({ offset, reading: false, step });
  const notOffered = isNotOfferedYet(read.error);
  const page = read.replaced && !notOffered ? undefined : members.data;
  if (page === undefined && (read.kind === "loading" || notOffered)) return null;
  const items = page?.items ?? [];
  const stepRead: PageRead = reading ? read : { ...read, fetchStatus: "idle" };
  const busy =
    save.isPending || members.isPlaceholderData || (reading && read.fetchStatus !== "idle");
  const unread = read.replaced ? apiErrorMessage(read.error, "Could not load members.") : undefined;
  const held = busy || read.replaced;
  return (
    <section aria-labelledby="members-heading">
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id="members-heading">
        Members
      </h2>
      {unread === undefined ? null : <PageError message={unread} reads={[read]} />}
      <RefreshFailed reads={[read]} what="the members" />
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
                      saving={save.isPending && save.variables?.email === member.email}
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </TableShell>
          {offset > 0 || page.total > page.limit ? (
            <div
              className={`mt-2 flex flex-wrap items-center gap-2 text-sm ${textSecondaryOnCanvas}`}
            >
              <MembersStep
                busy={busy}
                onPress={() =>
                  setPage({ offset: offset - pageSize, reading: true, step: "previous" })
                }
                read={step === "previous" ? stepRead : undefined}
                refused={unread ?? (offset === 0 ? "This is the first page." : undefined)}
              >
                Previous members
              </MembersStep>
              <span>Page {Math.floor(offset / pageSize) + 1}</span>
              <MembersStep
                busy={busy}
                onPress={() => setPage({ offset: offset + pageSize, reading: true, step: "next" })}
                read={step === "next" ? stepRead : undefined}
                refused={
                  unread ??
                  (offset + page.limit >= page.total ? "This is the last page." : undefined)
                }
              >
                Next members
              </MembersStep>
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
