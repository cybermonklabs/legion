import type { MeV2, ProjectAccess } from "@legion/contracts/dispatch-api-v2";
import { Property } from "@legion/design/compositions";
import { Switch } from "@legion/design/ui";
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import {
  ApiError,
  apiErrorMessage,
  projectAccessPersonRequest,
  projectAccessRequest,
  type WriteRequest,
} from "../../api/client";
import { useAnyPendingMutation } from "../../api/pending-writes";
import { meQuery, projectAccessQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import { focusNoScroll } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import {
  FactCell,
  ListTable,
  type ListTableKind,
  type ListTableRead,
  listTable,
  NameCell,
} from "../../components/ListTable";
import { PeoplePicker } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import type { DrawnColumn } from "../../components/table-columns";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { doubtedNote } from "../writes/keyed-write";
import { useDrawn, useKeyedWrite } from "../writes/useKeyedWrite";
import { useWriteSelection, useWrites } from "../writes/useWrites";
import { isLive } from "../writes/write-rows";
import type { Writes } from "../writes/write-store";
import { ConfirmDialog } from "./ConfirmDialog";
import {
  ListHeading,
  PersonSetting,
  SettingNote,
  SettingProblems,
  SHORT_PAGES,
  Unread,
} from "./setting-parts";

type AccessChange =
  | { kind: "visibility"; visibility: ProjectAccess["visibility"] }
  | { kind: "add-person" | "remove-person" | "transfer"; email: string };

interface RefusedChange {
  readonly error: Error;
  readonly input: AccessChange;
}

function accessRequest(project: string, input: AccessChange): WriteRequest<ProjectAccess> {
  switch (input.kind) {
    case "visibility":
      return projectAccessRequest(project, { visibility: input.visibility });
    case "transfer":
      return projectAccessRequest(project, { owner: input.email });
    case "add-person":
    case "remove-person":
      return projectAccessPersonRequest(project, input.email, input.kind === "add-person");
  }
}

function accessChange(request: WriteRequest): AccessChange {
  const email = request.path.split("/persons/")[1];
  if (email !== undefined) {
    return {
      email: decodeURIComponent(email),
      kind: request.method === "PUT" ? "add-person" : "remove-person",
    };
  }
  const body = request.body as { owner: string } | { visibility: ProjectAccess["visibility"] };
  return "owner" in body
    ? { email: body.owner, kind: "transfer" }
    : { kind: "visibility", visibility: body.visibility };
}

function accessChangeLabel(project: string, input: AccessChange): string {
  switch (input.kind) {
    case "visibility":
      return `Make ${project} ${input.visibility}`;
    case "transfer":
      return `Transfer ${project} ownership to ${input.email}`;
    case "add-person":
      return `Add ${input.email} to ${project} access`;
    case "remove-person":
      return `Remove ${input.email} from ${project} access`;
  }
}

function peopleAfter(people: readonly string[], input: AccessChange): readonly string[] {
  if (input.kind !== "add-person" && input.kind !== "remove-person") return people;
  const others = people.filter((person) => person !== input.email);
  return input.kind === "add-person" ? [...others, input.email] : others;
}

function storeAccess(
  client: QueryClient,
  project: string,
  answer: ProjectAccess | null,
  input: AccessChange
): Promise<void> {
  const { queryKey } = projectAccessQuery(project);
  if (input.kind !== "visibility") {
    replaceQueryData<ProjectAccess>(client, queryKey, (cached) => {
      if (answer !== null) return answer;
      if (cached === undefined) return undefined;
      return { ...cached, people: [...peopleAfter(cached.people ?? [], input)] };
    });
  }
  return client.invalidateQueries({ exact: true, queryKey });
}

const accessLine = "access:";
const watchedClients = new WeakSet<QueryClient>();

function watchUnawaitedLandings(client: QueryClient, writes: Writes): void {
  if (watchedClients.has(client)) return;
  watchedClients.add(client);
  const refused = new Set<number>();
  writes.onOutcome((outcome) => {
    const { write } = outcome;
    if (!write.target?.startsWith(accessLine)) return;
    if (outcome.kind === "refused") {
      refused.add(write.id);
      return;
    }
    const pressedAgain = refused.delete(write.id);
    if (outcome.kind !== "landed" || outcome.request === undefined) return;
    if (!write.resumed && !pressedAgain) return;
    const project = write.target.slice(accessLine.length);
    const answer = outcome.answer as ProjectAccess | null;
    void storeAccess(client, project, answer, accessChange(outcome.request));
  });
}

function asWanted(record: ProjectAccess, input: AccessChange): boolean {
  switch (input.kind) {
    case "visibility":
      return record.visibility === input.visibility;
    case "transfer":
      return record.owner === input.email;
    case "add-person":
    case "remove-person":
      return (record.people ?? []).includes(input.email) === (input.kind === "add-person");
  }
}

function envoyIsBehind({ error }: RefusedChange): boolean {
  return error instanceof ApiError && error.code === "PRIVATE_LIST_BEHIND";
}

function stillHolds(record: ProjectAccess, change: RefusedChange): boolean {
  if (envoyIsBehind(change)) return record.visibility === "private";
  return !asWanted(record, change.input);
}

function refusalText(change: RefusedChange): string {
  const { error } = change;
  if (envoyIsBehind(change)) {
    return "The project is private in Dispatch. Envoy has not confirmed yet that it holds the project's messages back. Dispatch keeps trying.";
  }
  if (error instanceof ApiError && error.code === "PRIVATE_SWITCH_UNAVAILABLE") {
    return "This project cannot be made private yet. It is still public.";
  }
  if (error instanceof ApiError && error.code === "MACHINE_LOGIN_APPROVAL_IN_FLIGHT") {
    return "Dispatch is still sending an approval for this person. Try again in a moment.";
  }
  return (
    doubtedNote(
      error,
      "the access change",
      "saved",
      "Making the change again is a new write, so check first that nobody has made a newer change."
    ) ?? apiErrorMessage(error, "Could not change project access.")
  );
}

export interface ProjectAccessView {
  readonly busy: boolean;
  readonly mayChange: boolean;
  readonly mayEdit: boolean;
  readonly missing: boolean;
  readonly people: {
    readonly heading: RefObject<HTMLHeadingElement | null>;
    readonly read: ListTableRead;
    readonly remove: (email: string, control: HTMLElement) => void;
    readonly ticked: readonly string[];
  };
  readonly person: string | undefined;
  readonly problems: (kinds: readonly AccessChange["kind"][]) => readonly string[];
  readonly project: string;
  readonly reader: {
    readonly error: unknown;
    readonly failed: boolean;
    readonly kind: MeV2["member_kind"] | undefined;
  };
  readonly record: ProjectAccess | undefined;
  readonly submit: (input: AccessChange) => void;
}

export function useProjectAccess(project: string): ProjectAccessView {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const query = projectAccessQuery(project);
  const access = useQuery(query);
  const me = useQuery({ ...meQuery(), enabled: access.isSuccess });
  const record = access.data;
  const full = me.isSuccess && me.data.kind === "user" && me.data.member_kind === "full";
  const mayEdit =
    full && record !== undefined && (me.data.admin === true || me.data.person === record.owner);
  const heading = useRef<HTMLHeadingElement>(null);
  const removing = useRef<HTMLElement>(null);
  const [refused, setRefused] = useState<readonly RefusedChange[]>([]);
  const drawn = useDrawn(project);
  const writeKey = ["project-access-write", project];
  const change = useKeyedWrite<ProjectAccess, AccessChange>({
    inline: () => drawn.current === project,
    label: (input) => accessChangeLabel(project, input),
    mutationKey: writeKey,
    onError: (error, input) => {
      setRefused((current) => [...current, { error, input }]);
      if (envoyIsBehind({ error, input })) {
        void queryClient.invalidateQueries({ exact: true, queryKey: query.queryKey });
      }
    },
    onSuccess: (answer, input) => {
      if (
        input.kind === "remove-person" &&
        document.activeElement === removing.current &&
        heading.current !== null
      ) {
        focusNoScroll(heading.current);
      }
      const read = storeAccess(queryClient, project, answer, input);
      return input.kind === "visibility" ? read : undefined;
    },
    request: (input) => accessRequest(project, input),
    target: () => `access:${project}`,
  });
  useLayoutEffect(() => watchUnawaitedLandings(queryClient, writes), [queryClient, writes]);
  const waiting = useWriteSelection(
    `access:${project}`,
    [{ target: `access:${project}` }],
    (rows) =>
      rows
        .filter(isLive)
        .sort((first, second) => first.joined - second.joined)
        .flatMap((row) => {
          const request = writes.requestOf(row.id);
          return request === undefined ? [] : [accessChange(request)];
        })
  );
  const busy = useAnyPendingMutation({ exact: true, mutationKey: writeKey });
  const submit = (input: AccessChange) => {
    if (!busy) setRefused([]);
    change.mutate(input);
  };
  return {
    busy,
    mayChange:
      access.isError || me.isError || (me.isSuccess && me.data.member_kind !== "restricted"),
    mayEdit,
    missing: access.error instanceof ApiError && access.error.code === "PROJECT_NOT_FOUND",
    people: {
      heading,
      read: access.isError || !me.isError ? access : me,
      remove: (email, control) => {
        removing.current = control;
        submit({ email, kind: "remove-person" });
      },
      ticked: waiting.reduce(peopleAfter, record?.people ?? []),
    },
    person: me.data?.person ?? undefined,
    problems: (kinds) => [
      ...new Set(
        refused
          .filter(
            (change) =>
              kinds.includes(change.input.kind) &&
              record !== undefined &&
              stillHolds(record, change)
          )
          .map((change) => `${accessChangeLabel(project, change.input)}: ${refusalText(change)}`)
      ),
    ],
    project,
    reader: { error: me.error, failed: me.isError, kind: me.data?.member_kind },
    record,
    submit,
  };
}

const OPEN = "Everyone except limited members can see it";
const CLOSED = "Only the owner and the people with access can see it";

export function AccessFields({ view }: { readonly view: ProjectAccessView }): ReactNode {
  const { busy, mayEdit, problems, project, record, submit } = view;
  const [askingPublic, setAskingPublic] = useState(false);
  const [newOwner, setNewOwner] = useState<string>();
  const ownerText = useRef<HTMLSpanElement>(null);
  const ownerPicker = useFocusHandOff(() => ownerText.current);
  if (record === undefined) {
    const { read } = view.people;
    return (
      <>
        <Property label="Owner">
          {read.isError ? (
            <QueryError
              error={read.error}
              message={apiErrorMessage(read.error, "Could not load who can see the project.")}
              onRetry={read.refetch}
              retryName="Retry loading who can see the project"
            />
          ) : (
            <Unread>Loading…</Unread>
          )}
        </Property>
        <Property label="Private project">
          <Unread>{read.isError ? "Not known" : "Loading…"}</Unread>
        </Property>
      </>
    );
  }
  const isPrivate = record.visibility === "private";
  const seenBy = isPrivate ? CLOSED : OPEN;
  return (
    <>
      <Property label="Owner">
        {mayEdit ? (
          <div ref={ownerPicker}>
            <PersonSetting
              held={busy}
              label="Owner"
              onPick={setNewOwner}
              person={record.owner}
              without={record.owner}
            />
          </div>
        ) : (
          <>
            <span ref={ownerText} tabIndex={-1}>
              {record.owner === "" ? "None" : record.owner}
            </span>
            {view.reader.failed || view.reader.kind === undefined ? null : (
              <SettingNote>Only the owner and administrators can change who can see it</SettingNote>
            )}
          </>
        )}
        <SettingProblems problems={problems(["transfer"])} />
      </Property>
      <Property label="Private project">
        {mayEdit ? (
          <Switch
            aria-label={`Private project: ${seenBy}`}
            checked={isPrivate}
            label={seenBy}
            {...heldPress(busy, () => {
              if (isPrivate) setAskingPublic(true);
              else submit({ kind: "visibility", visibility: "private" });
            })}
          />
        ) : (
          seenBy
        )}
        <SettingProblems problems={problems(["visibility"])} />
      </Property>
      {askingPublic && mayEdit ? (
        <ConfirmDialog
          confirmLabel="Make public"
          focusFirst="cancel"
          onCancel={() => setAskingPublic(false)}
          onConfirm={() => {
            submit({ kind: "visibility", visibility: "public" });
            setAskingPublic(false);
          }}
          title={`Make ${project} public?`}
        >
          Everyone except limited members can then read it.
        </ConfirmDialog>
      ) : null}
      {newOwner === undefined || !mayEdit ? null : (
        <ConfirmDialog
          confirmLabel="Transfer"
          onCancel={() => setNewOwner(undefined)}
          onConfirm={() => {
            submit({ email: newOwner, kind: "transfer" });
            setNewOwner(undefined);
          }}
          title={`Transfer ${project}?`}
        >
          {`${newOwner} becomes the owner in place of ${record.owner === "" ? "nobody" : record.owner}.`}
        </ConfirmDialog>
      )}
    </>
  );
}

interface ListedPerson {
  readonly email: string;
  readonly signedIn: boolean;
}

const holds = (words: string, search: string): boolean =>
  words.toLowerCase().includes(search.trim().toLowerCase());

const signedInWords = ({ signedIn }: ListedPerson): string => (signedIn ? "Yes" : "Not yet");

const SIGNED_IN: DrawnColumn<ListedPerson> = {
  by: signedInWords,
  cell: ({ row: { original } }) => <FactCell>{signedInWords(original)}</FactCell>,
  header: "Has signed in",
  id: "signed-in",
  min: 120,
  size: 140,
  values: (person) => [signedInWords(person)],
};

function peopleTable(whole: boolean): ListTableKind<ListedPerson> {
  return listTable<ListedPerson>({
    acts: 92,
    address: { ...SHORT_PAGES, prefix: "people", sorting: [{ desc: false, id: "person" }] },
    columns: [
      {
        by: ({ email }) => email,
        cell: ({ row: { original } }) => (
          <NameCell
            facts={whole ? [original.signedIn ? "has signed in" : "not signed in yet"] : []}
            name={original.email}
          />
        ),
        header: "Person",
        id: "person",
        min: 180,
        pinned: true,
        size: 320,
        text: ({ email }) => email,
      },
      ...(whole ? [SIGNED_IN] : []),
    ],
    fills: "person",
    getRowId: ({ email }) => email,
    id: "people",
    many: "people",
    matches: ({ email }, search) => holds(email, search),
    one: "person",
    pageScrolls: true,
  });
}

const EVERYONE = peopleTable(true);
const OWN_ENTRY = peopleTable(false);

const GROUPS = listTable<string>({
  address: { ...SHORT_PAGES, prefix: "groups", sorting: [{ desc: false, id: "group" }] },
  columns: [
    {
      by: (group) => group,
      cell: ({ row: { original } }) => <NameCell facts={[]} name={original} />,
      header: "Group",
      id: "group",
      min: 180,
      pinned: true,
      size: 320,
      text: (group) => group,
    },
  ],
  fills: "group",
  getRowId: (group) => group,
  id: "groups",
  many: "groups",
  matches: holds,
  one: "group",
  pageKeys: false,
  pageScrolls: true,
});

function shownPeople({ person, reader, record }: ProjectAccessView): ListedPerson[] | undefined {
  if (record === undefined || reader.kind === undefined) return undefined;
  const listed = record.people ?? [];
  const waiting = new Set(record.not_signed_in);
  const owner = record.owner.trim().toLowerCase();
  return (
    reader.kind === "restricted"
      ? listed.filter((email) => email === person || email === owner)
      : listed
  ).map((email) => ({ email, signedIn: !waiting.has(email) }));
}

export function AccessLists({ view }: { readonly view: ProjectAccessView }): ReactNode {
  const { busy, mayEdit, problems, reader, record } = view;
  const { heading, read, remove } = view.people;
  const limited = reader.kind === "restricted";
  const people = shownPeople(view);
  const groups = people === undefined || limited ? [] : (record?.groups ?? []);
  const added = problems(["add-person", "remove-person"]);
  return (
    <>
      <div className="min-w-0">
        <ListHeading
          count={limited ? undefined : people?.length}
          headingRef={heading}
          note={
            limited
              ? "Limited members see only their own entry and the owner's"
              : record?.visibility === "public"
                ? "Limited members on this list can see the project too"
                : undefined
          }
          title="People with access"
        >
          {mayEdit ? <AddPeople view={view} /> : null}
        </ListHeading>
        <ListTable
          acts={
            mayEdit
              ? ({ email }) => [
                  {
                    label: "Remove",
                    name: `Remove ${email}`,
                    onPress: (control) => remove(email, control),
                    pending: busy,
                  },
                ]
              : undefined
          }
          empty={
            people?.length !== 0
              ? "Nobody matches."
              : limited
                ? "You are not on this list."
                : "Nobody is on this list."
          }
          kind={limited ? OWN_ENTRY : EVERYONE}
          label="People with access"
          read={read}
          rowLabel={({ email }) => email}
          rows={people}
        >
          <SettingProblems problems={added} />
        </ListTable>
      </div>
      {groups.length === 0 ? null : (
        <div className="min-w-0">
          <ListHeading count={groups.length} title="Groups with access" />
          <ListTable
            empty="No group matches."
            kind={GROUPS}
            label="Groups with access"
            read={read}
            rowLabel={(group) => group}
            rows={groups}
          />
        </div>
      )}
    </>
  );
}

function AddPeople({ view }: { readonly view: ProjectAccessView }): ReactNode {
  const { record, submit } = view;
  const { ticked } = view.people;
  const [open, setOpen] = useState(false);
  const [pickedHere, setPickedHere] = useState<readonly string[]>([]);
  const pickable = new Set([...ticked, ...pickedHere]);
  const owner = record?.owner ?? "";
  return (
    <PeoplePicker
      clearable={false}
      label="People with access"
      onChange={(next) => {
        const added = next.find((email) => !ticked.includes(email));
        const email = added ?? ticked.find((person) => !next.includes(person));
        if (email === undefined) return;
        setPickedHere([...pickedHere, email]);
        submit({ email, kind: added === undefined ? "remove-person" : "add-person" });
      }}
      onOpenChange={(next) => {
        setOpen(next);
        setPickedHere([]);
      }}
      open={open}
      rows={(logins) => [...new Set([...logins, ...pickable])].sort()}
      selected={ticked}
      staysPut
      triggerAriaLabel="Add a person"
      triggerLook="plain"
      typed={{ accepts: "address", label: (address) => `Add ${address}` }}
      without={pickable.has(owner) ? undefined : owner}
    >
      + Add a person
    </PeoplePicker>
  );
}
