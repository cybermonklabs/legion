import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button, Dialog, DialogPopup, Field, Input } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { ApiError, api, type WriteBounds } from "../../api/client";
import { projectsQuery } from "../../api/queries";
import type { CreateIssueInput, Issue } from "../../api/types";
import { armHeldClick, heldField, useHeldThroughAnswer } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { textPrimaryOnSurface } from "../../theme/classes";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { resetTextareaHistory } from "../conversation/textarea-history";
import { buildIssuePath, routeProjectOf, unknownToShell } from "../refs/page-routes";
import { usePackageDialog } from "../shell/useDialog";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { RelatedItems } from "./RelatedItems";

const createIssue = (input: CreateIssueInput, bounds: WriteBounds): Promise<Issue> =>
  api.createIssue(input, bounds);

const FIELD_LABEL = "text-xs font-semibold text-text-muted";
const PROJECT_TRIGGER =
  "ds-press block h-9 w-full rounded-md border border-border-strong bg-bg px-2 text-left text-sm font-normal text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus disabled:cursor-not-allowed disabled:opacity-50 md:h-7";

export function CreateIssueDialog({
  onClose,
  createIssue: create = createIssue,
  newPage = false,
}: {
  onClose: () => void;
  createIssue?: (input: CreateIssueInput, bounds: WriteBounds) => Promise<Issue>;
  newPage?: boolean;
}): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const titleRef = useRef<HTMLInputElement>(null);
  const specRef = useRef<MentionFieldHandle | null>(null);
  const dialog = usePackageDialog({ initialFocusRef: titleRef, onClose });
  const projects = useQuery(projectsQuery());
  const routeProject = unknownToShell(location.pathname, newPage)
    ? undefined
    : routeProjectOf(location.pathname);
  const [project, setProject] = useState<string | undefined>(undefined);
  const [projectListOpen, setProjectListOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [spec, setSpec] = useState("");
  const [forcedDuplicateMessage, setForcedDuplicateMessage] = useState<string>();
  const submitGuard = useSubmitGuard();
  const refusalId = useId();
  const mutation = useKeyedWrite({
    inline: true,
    label: (input: CreateIssueInput) => `New issue “${input.title}”`,
    onSettled: () => submitGuard.release(),
    method: "POST",
    write: create,
    onSuccess: (issue) => {
      void queryClient.invalidateQueries({ queryKey: ["issues"] });
      void queryClient.invalidateQueries({ queryKey: projectsQuery().queryKey });
      if (issue !== null) {
        onClose();
        navigate(buildIssuePath({ key: issue.key, kind: "issue" }));
        return;
      }
      setTitle("");
      resetTextareaHistory(specRef.current?.textarea() ?? null, "");
      setSpec("");
    },
  });
  const held = useHeldThroughAnswer(mutation.isPending);

  const available = projects.data ?? [];
  const projectLabels = new Map(
    available.map((candidate) => [candidate.key, `${candidate.key} · ${candidate.name}`])
  );
  const selectedProject =
    project ??
    available.find((candidate) => candidate.key === routeProject)?.key ??
    available[0]?.key ??
    "";
  const trimmedTitle = title.trim();
  const refusal =
    selectedProject === "" || trimmedTitle === "" ? "Pick a project and write a title." : null;
  const refused = refusal === null ? undefined : { id: refusalId, words: refusal };
  const duplicate =
    mutation.error instanceof ApiError && mutation.error.code === "POSSIBLE_DUPLICATE"
      ? mutation.error
      : undefined;
  const forcing = held && mutation.variables?.force === true;
  const duplicateMessage =
    forcing && !mutation.isError ? forcedDuplicateMessage : duplicate?.message;
  const showCreateAnyway = duplicateMessage !== undefined;
  const submit = (force: boolean) => {
    if (held || refusal !== null) return;
    submitGuard.guard(() => {
      setForcedDuplicateMessage(force ? duplicate?.message : undefined);
      mutation.mutate({
        project: selectedProject,
        title: trimmedTitle,
        ...(spec.trim() === "" ? {} : { spec }),
        ...(force ? { force } : {}),
      });
    });
  };
  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    submit(false);
  };

  return (
    <Dialog {...dialog.root}>
      <DialogPopup
        {...dialog.popup}
        aria-label="Create issue"
        backdrop={50}
        className="space-y-3"
        placement="top"
        render={<form onSubmit={handleSubmit} />}
        width="lg"
      >
        <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>Create issue</h2>
        <div className="flex flex-col gap-1">
          <span aria-hidden="true" className={FIELD_LABEL}>
            Project
          </span>
          <MultiSelect
            disabled={mutation.isPending}
            emptyMessage={
              projects.isPending
                ? "Loading projects…"
                : projects.isError || available.length > 0
                  ? "No project matches that."
                  : "No projects yet"
            }
            error={projects.isError ? "Could not load projects." : null}
            label="Project"
            mode="single"
            onOpenChange={setProjectListOpen}
            onPick={setProject}
            open={projectListOpen}
            optionLabel={(key) => projectLabels.get(key)}
            options={available.map((candidate) => candidate.key)}
            searchLabel="Search projects"
            triggerClassName={PROJECT_TRIGGER}
            value={selectedProject === "" ? undefined : selectedProject}
          >
            {selectedProject === ""
              ? projects.isPending
                ? "Loading projects…"
                : "Choose a project"
              : undefined}
          </MultiSelect>
        </div>
        {projects.isSuccess && available.length === 0 ? (
          <p className={`text-sm ${textMutedOnSurface}`}>
            No projects yet — create one under Settings first.
          </p>
        ) : null}
        {projects.isError ? (
          <QueryError
            message="Could not load projects."
            onRetry={() => void projects.refetch()}
            retrying={projects.isFetching}
          />
        ) : null}
        <Field label="Title">
          <Input
            {...heldField(held)}
            maxLength={ISSUE_TITLE_MAX}
            onChange={(event) => {
              mutation.forgetUnanswered();
              setTitle(event.target.value);
            }}
            ref={titleRef}
            value={title}
          />
        </Field>
        <MentionField
          body={spec}
          className="text-sm"
          fieldRef={specRef}
          held={held}
          label="Spec (optional)"
          labelClassName={`block ${FIELD_LABEL}`}
          onChange={(change) => setSpec(change.body)}
          onKeyDown={(event) => submitOnModifiedEnter(event)}
          project={selectedProject}
          rows={3}
          writing={dispatchWritingBox("create-issue-spec", "issue-spec")}
        />
        <RelatedItems project={selectedProject} title={title} />
        {mutation.unanswered === undefined ? null : (
          <LandedWithoutAnswer what={`The issue “${mutation.unanswered.variables.title}”`} />
        )}
        {showCreateAnyway ? (
          <p className={`text-sm ${textSecondaryOnSurface}`} role="alert">
            {duplicateMessage}
          </p>
        ) : mutation.isError ? (
          <QueryError
            message={
              stoppedNote(mutation, "the new issue", "made") ??
              (mutation.error instanceof ApiError
                ? mutation.error.message
                : "Could not create the issue.")
            }
            onRetry={() => {
              if (!held && submitGuard.retryLast(mutation)) setForcedDuplicateMessage(undefined);
            }}
            retrying={mutation.isPending}
          />
        ) : null}
        {}
        {refusal === null ? null : (
          <p className={`text-right text-xs ${textMutedOnSurface}`} id={refusalId}>
            {refusal}
          </p>
        )}
        <div className="flex items-center justify-end gap-2">
          <Button onClick={onClose}>Cancel</Button>
          {showCreateAnyway ? (
            <Button
              onClick={(event) => {
                armHeldClick(event);
                submit(true);
              }}
              pending={held}
              refused={refused}
            >
              {held ? "Creating…" : "Create anyway"}
            </Button>
          ) : null}
          <Button
            onClick={armHeldClick}
            pending={held}
            refused={refused}
            type="submit"
            variant="primary"
          >
            {held ? "Creating…" : "Create"}
          </Button>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
