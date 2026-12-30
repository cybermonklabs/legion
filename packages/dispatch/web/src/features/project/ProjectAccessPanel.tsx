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
import { useAnyPendingMutation } from "../../api/pending-writes";
import { meQuery, projectAccessQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { ProjectAccess } from "../../api/types";
import { focusNoScroll } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PeoplePicker } from "../../components/PeoplePicker";
import { PrivacyBadge } from "../../components/PrivacyBadge";
import { QueryError } from "../../components/QueryError";
import { switchOffBg, switchOnBg, switchThumbBg, textMutedOnCanvas } from "../../theme/classes";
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
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { isLive, useWriteSelection, useWrites, type Writes } from "../writes/write-store";
import { AgentsStillRunning } from "./AgentsStillRunning";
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
): void {
  const { queryKey } = projectAccessQuery(project);
  replaceQueryData<ProjectAccess>(client, queryKey, (cached) => {
    if (answer !== null) return answer;
    if (cached === undefined) return undefined;
    return { ...cached, people: [...peopleAfter(cached.people ?? [], input)] };
  });
  if (answer === null) {
    void client.invalidateQueries({ exact: true, queryKey, refetchType: "none" });
  }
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
    storeAccess(client, project, answer, accessChange(outcome.request));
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

function switchRefusal({ error, input }: RefusedChange): string | undefined {
  if (input.kind !== "visibility" || !(error instanceof ApiError)) return undefined;
  switch (error.code) {
    case "PROJECT_OWNER_REQUIRED":
      return "Only the owner or an administrator can change this.";
    case "PRIVATE_SWITCH_UNAVAILABLE":
    case "PRIVATE_SWITCH_ROW_RULES":
      return "Private projects are not turned on.";
    case "PRIVATE_SWITCH_SLACK_CHANNEL":
      return `${error.message}.`;
    default:
      return undefined;
  }
}

const storeNames: ReadonlyMap<string, string> = new Map([
  ["cipher", "Cipher"],
  ["envoy-login", "Envoy's login"],
  ["session-databases", "Legion's session database"],
  ["sign-in", "the sign-in"],
]);

const namesInWords = new Intl.ListFormat("en-GB");

function switchLine({ closing, visibility }: ProjectAccess, canEdit: boolean): string | undefined {
  if (visibility === "public") {
    return canEdit
      ? "If you make it private, engineers can still read earlier agent conversations."
      : undefined;
  }
  if (closing === undefined) return undefined;
  const missing = (closing.missing ?? []).map((name) => storeNames.get(name) ?? name);
  return missing.length === 0
    ? "Going private, about 30 minutes"
    : `Going private, waiting for ${namesInWords.format(missing)}`;
}

function refusalText(project: string, { error, input }: RefusedChange): string {
  if (error instanceof ApiError && error.code === "MACHINE_LOGIN_APPROVAL_IN_FLIGHT") {
    return "Dispatch is still sending an approval for this person. Try again in a moment.";
  }
  if (error instanceof SendStoppedError) {
    const { method } = accessRequest(project, input);
    return stoppedWriteNote("the access change", "saved", { method, stopped: error });
  }
  return apiErrorMessage(error, "Could not change project access.");
}

const headingClass = `font-semibold ${textPrimaryOnCanvas}`;
const wrap = "min-w-0 [overflow-wrap:anywhere]";

export function ProjectAccessPanel({
  name,
  project,
  standalone = false,
}: {
  name: string;
  project: string;
  standalone?: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const query = projectAccessQuery(project);
  const access = useQuery(query);
  const record = access.data;
  useDocumentTitle(`${project} access · Dispatch`, standalone && record !== undefined);
  const me = useQuery({ ...meQuery(), enabled: record !== undefined });
  const full = me.isSuccess && me.data.kind === "user" && me.data.member_kind === "full";
  const owner = full && me.data.person === record?.owner;
  const canEdit = owner || (full && me.data.admin === true);
  const accessHeading = useRef<HTMLHeadingElement>(null);
  const transferSection = useRef<HTMLElement>(null);
  const peopleHeading = useRef<HTMLHeadingElement>(null);
  const removing = useRef<HTMLButtonElement>(null);
  const [askingPublic, setAskingPublic] = useState(false);
  const [newOwner, setNewOwner] = useState<string>();
  const [openList, setOpenList] = useState<"people" | "owner">();
  const [pickedHere, setPickedHere] = useState<readonly string[]>([]);
  const [refused, setRefused] = useState<readonly RefusedChange[]>([]);
  const drawn = useRef(false);
  useLayoutEffect(() => {
    drawn.current = true;
    return () => {
      drawn.current = false;
    };
  }, []);
  const writeKey = ["project-access-write", project];
  const change = useKeyedWrite<ProjectAccess, AccessChange>({
    inline: () => drawn.current,
    label: (input) => accessChangeLabel(project, input),
    mutationKey: writeKey,
    onError: (error, input) => setRefused((current) => [...current, { error, input }]),
    onSuccess: (record, input) => {
      if (
        input.kind === "remove-person" &&
        document.activeElement === removing.current &&
        peopleHeading.current !== null
      ) {
        focusNoScroll(peopleHeading.current);
      }
      if (
        input.kind === "transfer" &&
        transferSection.current?.contains(document.activeElement) &&
        accessHeading.current !== null
      ) {
        focusNoScroll(accessHeading.current);
      }
      storeAccess(queryClient, project, record, input);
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

  if (access.error instanceof ApiError && access.error.code === "PROJECT_NOT_FOUND") {
    return <NotFoundPage />;
  }
  if (record === undefined) {
    return access.isError ? (
      <QueryError
        message={apiErrorMessage(access.error, "Could not load project access.")}
        onRetry={() => void access.refetch()}
        retrying={access.isFetching}
      />
    ) : (
      <p role="status">Loading project access…</p>
    );
  }
  const isPrivate = record.visibility === "private";
  const line = switchLine(record, canEdit);
  const refusals = new Set(
    refused
      .filter(({ input }) => !asWanted(record, input))
      .map(
        (change) =>
          switchRefusal(change) ??
          `${accessChangeLabel(project, change.input)}: ${refusalText(project, change)}`
      )
  );
  const restricted = me.data?.member_kind === "restricted";
  const person = me.data?.person;
  const listedPeople = record.people ?? [];
  const listedOwner = restricted ? record.owner.trim().toLowerCase() : record.owner;
  const people = !me.isSuccess
    ? []
    : restricted
      ? listedPeople.filter((email) => email === person || email === listedOwner)
      : listedPeople;
  const ticked = waiting.reduce(peopleAfter, listedPeople);
  const pickable = new Set([...ticked, ...pickedHere]);
  const showFullList = me.isSuccess && !restricted;
  const groups = record.groups ?? [];
  const notSignedIn = showFullList ? new Set(record.not_signed_in) : undefined;
  return (
    <div className="max-w-2xl space-y-6">
      <section aria-labelledby="project-access-heading" className="space-y-2">
        {standalone ? (
          <div className="flex flex-wrap items-center gap-2">
            <h1
              className={`text-xl ${headingClass}`}
              id="project-access-heading"
              ref={accessHeading}
              tabIndex={-1}
            >
              {project} access
            </h1>
            <PrivacyBadge project={project} />
          </div>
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
        {canEdit ? (
          <button
            aria-checked={isPrivate}
            aria-describedby={line === undefined ? undefined : "project-access-line"}
            className={`flex min-h-11 items-center gap-2 text-sm md:min-h-9 ${textPrimaryOnCanvas}`}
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
            Private
          </button>
        ) : null}
        {line === undefined ? null : (
          <p className={`${wrap} text-sm ${textMutedOnCanvas}`} id="project-access-line">
            {line}
          </p>
        )}
      </section>
      {me.isError ? (
        <QueryError
          message="Could not check project access permissions."
          onRetry={() => void me.refetch()}
          retrying={me.isFetching}
        />
      ) : null}
      {refusals.size === 0 ? null : (
        <div className={`${wrap} space-y-1 text-sm ${dangerText}`} role="alert">
          {[...refusals].map((text) => (
            <p key={text}>{text}</p>
          ))}
        </div>
      )}
      {record.running === undefined ? null : (
        <AgentsStillRunning
          onRetry={() => void access.refetch()}
          retrying={access.isFetching}
          running={record.running}
        />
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
        <section
          aria-labelledby="project-access-transfer"
          className="space-y-2"
          ref={transferSection}
        >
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
          confirmLabel="Make public"
          onCancel={() => setAskingPublic(false)}
          onConfirm={() => {
            submit({ kind: "visibility", visibility: "public" });
            setAskingPublic(false);
          }}
          title={`Make ${name} public?`}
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
