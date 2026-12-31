import { Button } from "@legion/design/ui";
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import {
  ApiError,
  apiErrorMessage,
  projectAccessPersonRequest,
  projectAccessRequest,
  type WriteRequest,
} from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { useAnyPendingMutation } from "../../api/pending-writes";
import { meQuery, projectAccessQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { ProjectAccess } from "../../api/types";
import {
  armAcceptedPress,
  focusLost,
  focusNoScroll,
  useFocusLossOwner,
} from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PageError } from "../../components/PageError";
import { PeoplePicker } from "../../components/PeoplePicker";
import { RefreshFailed } from "../../components/RefreshFailed";
import { switchOffBg, switchOnBg, switchThumbBg } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useDrawn, useKeyedWrite } from "../writes/useKeyedWrite";
import { isLive, useWriteSelection, useWrites, type Writes } from "../writes/write-store";
import { ConfirmDialog } from "./ConfirmDialog";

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
  if (error instanceof SendStoppedError) {
    return stoppedWriteNote("the access change", "saved", {
      anew: "Making the change again is a new write, so check first that nobody has made a newer change.",
      stopped: error,
    });
  }
  return apiErrorMessage(error, "Could not change project access.");
}

const headingClass = `font-semibold ${textPrimaryOnCanvas}`;
const wrap = "min-w-0 [overflow-wrap:anywhere]";

export function ProjectAccessPanel({
  project,
  standalone = false,
}: {
  project: string;
  standalone?: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const query = projectAccessQuery(project);
  const access = useQuery(query);
  const read = usePageRead(query.queryKey, access);
  const drawn = !read.replaced && access.data !== undefined;
  useDocumentTitle(`${project} access · Dispatch`, standalone && drawn);
  const me = useQuery({ ...meQuery(), enabled: drawn });
  const rights = usePageRead(meQuery().queryKey, me);
  const caller = rights.replaced ? undefined : me.data;
  const full = caller?.kind === "user" && caller.member_kind === "full";
  const owner = full && drawn && caller.person === access.data.owner;
  const canEdit = owner || (full && caller.admin === true);
  const accessHeading = useRef<HTMLHeadingElement>(null);
  const peopleHeading = useRef<HTMLHeadingElement>(null);
  const removing = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const landing = useRef<HTMLElement | null>(null);
  useFocusLossOwner(panel, () => {
    const heading = landing.current;
    landing.current = null;
    return heading !== null && focusLost() && focusNoScroll(heading);
  });
  const [askingPublic, setAskingPublic] = useState(false);
  const [newOwner, setNewOwner] = useState<string>();
  const [openList, setOpenList] = useState<"people" | "owner">();
  const [pickedHere, setPickedHere] = useState<readonly string[]>([]);
  const [refused, setRefused] = useState<readonly RefusedChange[]>([]);
  const shownProject = useDrawn(project);
  const writeKey = ["project-access-write", project];
  const change = useKeyedWrite<ProjectAccess, AccessChange>({
    inline: () => shownProject.current === project,
    label: (input) => accessChangeLabel(project, input),
    mutationKey: writeKey,
    onError: (error, input) => {
      setRefused((current) => [...current, { error, input }]);
      if (envoyIsBehind({ error, input })) {
        void queryClient.invalidateQueries({ exact: true, queryKey: query.queryKey });
      }
    },
    onSuccess: (record, input) => {
      landing.current =
        input.kind === "remove-person" && document.activeElement === removing.current
          ? peopleHeading.current
          : input.kind === "transfer"
            ? accessHeading.current
            : null;
      const read = storeAccess(queryClient, project, record, input);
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
    if (!canEdit) return;
    if (!busy) setRefused([]);
    change.mutate(input);
  };

  if (read.error instanceof ApiError && read.error.code === "PROJECT_NOT_FOUND") {
    return <NotFoundPage />;
  }
  if (read.replaced) {
    return (
      <PageError
        message={apiErrorMessage(read.error, "Could not load project access.")}
        reads={[read]}
      />
    );
  }
  if (access.data === undefined) {
    return <p role="status">Loading project access…</p>;
  }
  const record = access.data;
  const isPrivate = record.visibility === "private";
  const refusals = new Set(
    refused
      .filter((change) => stillHolds(record, change))
      .map((change) => `${accessChangeLabel(project, change.input)}: ${refusalText(change)}`)
  );
  const restricted = caller?.member_kind === "restricted";
  const person = caller?.person;
  const listedPeople = record.people ?? [];
  const listedOwner = restricted ? record.owner.trim().toLowerCase() : record.owner;
  const people =
    caller === undefined
      ? []
      : restricted
        ? listedPeople.filter((email) => email === person || email === listedOwner)
        : listedPeople;
  const ticked = waiting.reduce(peopleAfter, listedPeople);
  const pickable = new Set([...ticked, ...pickedHere]);
  const showFullList = caller !== undefined && !restricted;
  const groups = record.groups ?? [];
  const notSignedIn = showFullList ? new Set(record.not_signed_in) : undefined;
  return (
    <div className="max-w-2xl space-y-6" ref={panel}>
      <RefreshFailed reads={[read, rights]} what="the project access" />
      <section aria-labelledby="project-access-heading" className="space-y-2">
        {standalone ? (
          <h1
            className={`text-xl ${headingClass}`}
            id="project-access-heading"
            ref={accessHeading}
            tabIndex={-1}
          >
            {project} access
          </h1>
        ) : (
          <h2
            className={headingClass}
            id="project-access-heading"
            ref={accessHeading}
            tabIndex={-1}
          >
            Project access
          </h2>
        )}
        <p className={`${wrap} text-sm ${textPrimaryOnCanvas}`}>
          Owner: {record.owner === "" ? "No owner" : <strong>{record.owner}</strong>}
        </p>
        <div className={`flex flex-wrap items-center gap-2 text-sm ${textPrimaryOnCanvas}`}>
          {canEdit ? (
            <button
              aria-checked={isPrivate}
              aria-label="Private project"
              className="inline-flex min-h-11 shrink-0 items-center md:min-h-9"
              {...heldPress(busy, () => {
                if (isPrivate) setAskingPublic(true);
                else submit({ kind: "visibility", visibility: "private" });
              })}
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
          ) : null}
          <span>Visibility: {isPrivate ? "Private" : "Public"}</span>
        </div>
      </section>
      {rights.replaced ? (
        <PageError message="Could not check project access permissions." reads={[rights]} />
      ) : null}
      {refusals.size === 0 ? null : (
        <div className={`${wrap} space-y-1 text-sm ${dangerText}`} role="alert">
          {[...refusals].map((text) => (
            <p key={text}>{text}</p>
          ))}
        </div>
      )}
      <section aria-labelledby="project-access-people" className="space-y-2">
        <h2 className={headingClass} id="project-access-people" ref={peopleHeading} tabIndex={-1}>
          People on the access list
        </h2>
        {restricted ? (
          <p className={`text-sm ${textSecondaryOnCanvas}`}>
            Limited members see only their own entry and the owner's.
          </p>
        ) : null}
        {people.length > 0 ? (
          <ul className={`rounded-lg border ${card} ${borderDefault}`}>
            {people.map((email) => (
              <li
                className={`flex flex-wrap items-center justify-between gap-2 border-b p-3 last:border-0 ${borderDefault}`}
                key={email}
              >
                <div className={wrap}>
                  <p>{email}</p>
                  {notSignedIn?.has(email) ? (
                    <p className={`text-sm ${textSecondaryOnCanvas}`}>Not signed in yet</p>
                  ) : null}
                </div>
                {canEdit ? (
                  <Button
                    aria-label={`Remove ${email}`}
                    onClick={(event) => {
                      removing.current = event.currentTarget;
                      armAcceptedPress(event.currentTarget);
                      submit({ kind: "remove-person", email });
                    }}
                    pending={busy}
                    variant="secondary-compact"
                  >
                    Remove
                  </Button>
                ) : null}
              </li>
            ))}
          </ul>
        ) : showFullList ? (
          <p className={`text-sm ${textSecondaryOnCanvas}`}>No people on the access list.</p>
        ) : null}
        {canEdit ? (
          <PeoplePicker
            clearable={false}
            label="People on the access list"
            onChange={(next) => {
              const added = next.find((email) => !ticked.includes(email));
              const email = added ?? ticked.find((person) => !next.includes(person));
              if (email === undefined) return;
              setPickedHere([...pickedHere, email]);
              submit({ kind: added === undefined ? "remove-person" : "add-person", email });
            }}
            onOpenChange={(next) => {
              setOpenList(next ? "people" : undefined);
              setPickedHere([]);
            }}
            open={openList === "people"}
            rows={(logins) => [...new Set([...logins, ...pickable])].sort()}
            selected={ticked}
            staysPut
            typed={{ accepts: "address", label: (address) => `Add ${address}` }}
            without={pickable.has(record.owner) ? undefined : record.owner}
          >
            Add people
          </PeoplePicker>
        ) : null}
      </section>
      {showFullList && groups.length > 0 ? (
        <section aria-labelledby="project-access-groups" className="space-y-2">
          <h2 className={headingClass} id="project-access-groups">
            Groups on the access list
          </h2>
          <ul className={`rounded-lg border ${card} ${borderDefault}`}>
            {groups.map((group) => (
              <li className={`${wrap} px-3 py-2`} key={group}>
                {group}
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {canEdit ? (
        <section aria-labelledby="project-access-transfer" className="space-y-2">
          <h2 className={headingClass} id="project-access-transfer">
            Transfer ownership
          </h2>
          <PeoplePicker
            ariaDisabled={busy}
            label="Choose new owner"
            mode="single"
            onOpenChange={(next) => setOpenList(next && !busy ? "owner" : undefined)}
            onPick={setNewOwner}
            open={openList === "owner"}
            without={record.owner}
          />
        </section>
      ) : null}
      {askingPublic && canEdit ? (
        <ConfirmDialog
          body="Everybody can then read it."
          confirmLabel="Make public"
          focusFirst="cancel"
          onCancel={() => setAskingPublic(false)}
          onConfirm={() => {
            submit({ kind: "visibility", visibility: "public" });
            setAskingPublic(false);
          }}
          title={`Make ${project} public?`}
        />
      ) : null}
      {newOwner === undefined || !canEdit ? null : (
        <ConfirmDialog
          body={
            <span className={wrap}>
              Give ownership of {project} to {newOwner}?
            </span>
          }
          confirmLabel="Transfer ownership"
          onCancel={() => setNewOwner(undefined)}
          onConfirm={() => {
            submit({ kind: "transfer", email: newOwner });
            setNewOwner(undefined);
          }}
          title="Transfer ownership?"
        />
      )}
    </div>
  );
}
