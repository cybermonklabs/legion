import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { ApiError, api, apiErrorMessage } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { meQuery, projectAccessQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { ProjectAccess } from "../../api/types";
import {
  armAcceptedPress,
  focusLost,
  focusNoScroll,
  useFocusLossOwner,
} from "../../components/focus-place";
import { heldField, heldOrDisabled, heldPress } from "../../components/held-press";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { switchOffBg, switchOnBg, switchThumbBg } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  secondaryButtonCompact,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { ConfirmDialog } from "./ConfirmDialog";

type AccessChange =
  | { kind: "visibility"; visibility: ProjectAccess["visibility"] }
  | { kind: "add-person" | "remove-person" | "transfer"; email: string };

const headingClass = `font-semibold ${textPrimaryOnCanvas}`;
const wrap = "min-w-0 [overflow-wrap:anywhere]";

function EmailForm({
  action,
  email,
  held,
  label,
  onChange,
  onSubmit,
}: {
  action: string;
  email: string;
  held: boolean;
  label: string;
  onChange: (email: string) => void;
  onSubmit: (email: string) => void;
}): ReactNode {
  return (
    <form
      className="flex flex-wrap items-end gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        const address = email.trim();
        if (!held && address !== "") onSubmit(address);
      }}
    >
      <label className={`grid min-w-0 flex-1 basis-48 gap-1 text-sm ${textSecondaryOnCanvas}`}>
        {label}
        <input
          className={`min-h-11 w-full rounded-md px-3 py-2 md:min-h-9 ${inputClasses(false)}`}
          {...heldField(held)}
          onChange={(event) => onChange(event.target.value)}
          required
          type="email"
          value={email}
        />
      </label>
      {/* biome-ignore lint/plugin/native-control: main's native control; the design Button takes no className, so it cannot draw this control unchanged */}
      <button className={secondaryButtonCompact} type="submit" {...heldOrDisabled(held, false)}>
        {action}
      </button>
    </form>
  );
}

export function ProjectAccessPanel({
  project,
  standalone = false,
}: {
  project: string;
  standalone?: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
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
  const panel = useRef<HTMLDivElement>(null);
  const landing = useRef<HTMLElement | null>(null);
  useFocusLossOwner(panel, () => {
    const heading = landing.current;
    landing.current = null;
    return heading !== null && focusLost() && focusNoScroll(heading);
  });
  const [newOwner, setNewOwner] = useState<string>();
  const [personEmail, setPersonEmail] = useState("");
  const [ownerEmail, setOwnerEmail] = useState("");
  const change = useKeyedWrite<ProjectAccess, AccessChange>({
    inline: true,
    label: () => `${project} access`,
    method: (input) => (input.kind === "remove-person" ? "DELETE" : "PUT"),
    write: (input, bounds) => {
      switch (input.kind) {
        case "visibility":
          return api.putProjectAccess(project, { visibility: input.visibility }, bounds);
        case "add-person":
          return api.addProjectAccessPerson(project, input.email, bounds);
        case "remove-person":
          return api.removeProjectAccessPerson(project, input.email, bounds);
        case "transfer":
          return api.putProjectAccess(project, { owner: input.email }, bounds);
      }
    },
    onSuccess: (record, input) => {
      landing.current =
        input.kind === "remove-person"
          ? peopleHeading.current
          : input.kind === "transfer"
            ? accessHeading.current
            : null;
      if (record !== null) replaceQueryData(queryClient, query.queryKey, () => record);
      if (input.kind === "add-person") setPersonEmail("");
      if (input.kind === "transfer") setOwnerEmail("");
    },
  });
  const submit = (input: AccessChange) => {
    if (canEdit && !change.isPending) change.mutate(input);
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
  const refusal = change.error;
  const unavailable = refusal instanceof ApiError && refusal.code === "PRIVATE_SWITCH_UNAVAILABLE";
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
              {...heldPress(change.isPending, () =>
                submit({
                  kind: "visibility",
                  visibility: isPrivate ? "public" : "private",
                })
              )}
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
      {refusal === null ? null : (
        <p className={`${wrap} text-sm ${dangerText}`} role="alert">
          {unavailable
            ? "Private projects are not available yet. This project is still public."
            : refusal instanceof ApiError && refusal.code === "MACHINE_LOGIN_APPROVAL_IN_FLIGHT"
              ? "Dispatch is still sending an approval for this person. Try again in a moment."
              : (stoppedNote(change, "the access change", "saved") ??
                apiErrorMessage(refusal, "Could not change project access."))}
        </p>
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
                  <button
                    aria-label={`Remove ${email}`}
                    className={secondaryButtonCompact}
                    aria-disabled={change.isPending || undefined}
                    onClick={(event) => {
                      if (change.isPending) return;
                      armAcceptedPress(event.currentTarget);
                      submit({ kind: "remove-person", email });
                    }}
                    type="button"
                  >
                    Remove
                  </button>
                ) : null}
              </li>
            ))}
          </ul>
        ) : showFullList ? (
          <p className={`text-sm ${textSecondaryOnCanvas}`}>No people on the access list.</p>
        ) : null}
        {canEdit ? (
          <EmailForm
            action="Add person"
            email={personEmail}
            held={change.isPending}
            label="Email to add"
            onChange={setPersonEmail}
            onSubmit={(email) => submit({ kind: "add-person", email })}
          />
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
          <EmailForm
            action="Transfer ownership"
            email={ownerEmail}
            held={change.isPending}
            label="New owner's email"
            onChange={setOwnerEmail}
            onSubmit={setNewOwner}
          />
        </section>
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
