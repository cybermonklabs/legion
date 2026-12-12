import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/components/Button";
import { Dialog, DialogPopup } from "@legion/design/components/Dialog";
import { Field } from "@legion/design/components/Field";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { RefusableButton } from "@legion/design/components/RefusableButton";
import { textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  inputClasses,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { ApiError, api, type WriteBounds } from "../../api/client";
import { projectsQuery } from "../../api/queries";
import type { CreateIssueInput, Issue } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { MentionField } from "../conversation/MentionField";
import { buildIssuePath, routeProjectOf, unknownToShell } from "../refs/page-routes";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { RelatedItems } from "./RelatedItems";

const createIssue = (input: CreateIssueInput, bounds: WriteBounds): Promise<Issue> =>
  api.createIssue(input, bounds);

/**
 * The `c` shortcut's minimal create-issue dialog: project (preselecting the route's project),
 * title, and an optional first spec line. Mounted only while open, so its draft and error state
 * start fresh each time and the foundation dialog restores focus to the caller on close. A server
 * `POSSIBLE_DUPLICATE` answer is shown with its candidate and can be overridden with
 * **Create anyway** (`force`), the same path an agent takes. Success opens the new issue. While
 * a person types a title, the dialog lists the related items the check finds for it, so a
 * duplicate is seen before it is filed.
 *
 * The project is the shared list's single pick (`MultiSelect`), whose text box narrows the
 * projects as the reader types (`KEY · name`), held while the create is out. Its panel is
 * portalled out of the dialog in the layer over it, so its options take the press rather than the
 * backdrop, and Escape and Tab in the list are the list's: they close it and leave the reader on
 * its trigger, inside the dialog, whose own Escape and Tab
 * cycle then take over. It says the projects are loading while their read is out, and that they
 * could not be loaded where it failed, as the dialog does beside it.
 *
 * While the create is out, the reader's press stays where they made it. Title and Spec are held:
 * `aria-disabled` and read-only, never disabled. Create and Create anyway are held by
 * `aria-disabled` (`RefusableButton`'s `busy`). So the field or the button the reader submitted
 * from keeps the focus, and a submit then sends nothing. A create that lands with no answer
 * empties the title, and Create then refuses with its reason while the draft has no title or no
 * project, by `aria-disabled` too, with the focus still on it: neither button is ever `disabled`.
 */
export function CreateIssueDialog({
  onClose,
  createIssue: create = createIssue,
  newPage = false,
}: {
  onClose: () => void;
  /** Write seam for tests; defaults to the real API. */
  createIssue?: (input: CreateIssueInput, bounds: WriteBounds) => Promise<Issue>;
  /** Whether the reader draws the new issue page (`useIssuePageChoice`). Where they do not, an
   *  address of that page alone preselects no project, as on `main` (`unknownToShell`). */
  newPage?: boolean;
}): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const titleRef = useRef<HTMLInputElement>(null);
  const projects = useQuery(projectsQuery());
  const routeProject = unknownToShell(location.pathname, newPage)
    ? undefined
    : routeProjectOf(location.pathname);
  const [project, setProject] = useState<string | undefined>(undefined);
  const [projectListOpen, setProjectListOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [spec, setSpec] = useState("");
  const submitGuard = useSubmitGuard();
  const refusalId = useId();
  // The dialog shows a refusal itself, beside the draft it was refused over.
  const mutation = useKeyedWrite({
    inline: true,
    // An issue's title goes in as the characters it is: the reading list's `write-label`
    // (`DISPATCH_READING_SURFACES`) says why.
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
      // Made, with no answer to open: the draft goes, so a second press makes nothing, and the
      // dialog says what was made (`mutation.unanswered`).
      setTitle("");
      setSpec("");
    },
  });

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
  const trimmedSpec = spec.trim();
  // What the draft still lacks, which refuses Create and Create anyway alike; a create already
  // in flight is the other thing that holds them, and that one is each button's `busy`.
  const refusal =
    selectedProject === "" || trimmedTitle === "" ? "Pick a project and write a title." : null;
  const submit = (force: boolean) =>
    submitGuard.guard(() =>
      mutation.mutate({
        project: selectedProject,
        title: trimmedTitle,
        ...(trimmedSpec === "" ? {} : { spec: trimmedSpec }),
        ...(force ? { force } : {}),
      })
    );
  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    // Create swallows a refused click itself, but Enter in a field submits the form without
    // passing through it, so the form owes the same check.
    if (refusal === null && !mutation.isPending) {
      submit(false);
    }
  };
  const duplicate =
    mutation.error instanceof ApiError && mutation.error.code === "POSSIBLE_DUPLICATE"
      ? mutation.error
      : undefined;

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogPopup
        aria-label="Create issue"
        initialFocus={titleRef}
        className="max-h-dvh w-full max-w-lg overflow-y-auto"
        render={<form onSubmit={handleSubmit} />}
      >
        <h2 className={`type-body font-semibold ${textPrimaryOnSurface}`}>Create issue</h2>
        <div className={`type-body font-medium ${textSecondaryOnSurface}`}>
          <span aria-hidden="true">Project</span>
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
            triggerClassName={`mt-1 block min-h-11 w-full rounded-control border px-3 py-2 text-left type-body font-normal outline-none ${inputClasses(true)} ${textPrimaryOnSurface}`}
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
          <p className={`type-body ${textMutedOnSurface}`}>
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
        <Field
          label="Title"
          held={mutation.isPending}
          className="min-h-11 px-3 py-2 font-normal"
          maxLength={ISSUE_TITLE_MAX}
          onChange={(event) => {
            mutation.forgetUnanswered();
            setTitle(event.target.value);
          }}
          ref={titleRef}
          type="text"
          value={title}
        />
        <MentionField
          body={spec}
          className="type-body"
          held={mutation.isPending}
          label="Spec (optional)"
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
        {mutation.isError ? (
          duplicate === undefined ? (
            <QueryError
              message={
                // A create the reader stopped may have made the issue, and Retry makes that
                // very press again (`retryLast`); Create is a press of its own.
                stoppedNote(mutation, "the new issue", "made") ??
                (mutation.error instanceof ApiError
                  ? mutation.error.message
                  : "Could not create the issue.")
              }
              onRetry={() => submitGuard.retryLast(mutation)}
              retrying={mutation.isPending}
            />
          ) : (
            <p className={`type-body ${textSecondaryOnSurface}`} role="alert">
              {duplicate.message}
            </p>
          )
        ) : null}
        {/* The reason Create and Create anyway refuse, on screen beside the draft it was
            refused over, and the description both buttons carry. */}
        {refusal === null ? null : (
          <p className={`text-right type-meta ${textMutedOnSurface}`} id={refusalId}>
            {refusal}
          </p>
        )}
        <div className="flex items-center justify-end gap-2">
          <Button className="min-h-11" onClick={onClose} type="button">
            Cancel
          </Button>
          {duplicate === undefined ? null : (
            <RefusableButton
              busy={mutation.isPending ? "Create anyway" : undefined}
              look="secondary"
              onPress={() => submit(true)}
              refusal={refusal}
              refusalShownBy={refusalId}
            >
              Create anyway
            </RefusableButton>
          )}
          <RefusableButton
            busy={mutation.isPending ? "Creating…" : undefined}
            className="min-h-11"
            refusal={refusal}
            refusalShownBy={refusalId}
            type="submit"
          >
            Create
          </RefusableButton>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
