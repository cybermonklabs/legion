import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useId, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { ApiError, api, type WriteBounds } from "../../api/client";
import { projectsQuery } from "../../api/queries";
import type { CreateIssueInput, Issue } from "../../api/types";
import { heldField, useHeldThroughAnswer } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  inputClasses,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { resetTextareaHistory } from "../conversation/textarea-history";
import { buildIssuePath, routeProjectOf, unknownToShell } from "../refs/page-routes";
import { useDialog } from "../shell/useDialog";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { RelatedItems } from "./RelatedItems";

const createIssue = (input: CreateIssueInput, bounds: WriteBounds): Promise<Issue> =>
  api.createIssue(input, bounds);

/**
 * The `c` shortcut's minimal create-issue dialog: project (preselecting the route's project),
 * title, and an optional first spec line. Mounted only while open, so its draft and error state
 * start fresh each time and `useDialog` restores focus to the caller on close. A server
 * `POSSIBLE_DUPLICATE` answer is shown with its candidate and can be overridden with
 * **Create anyway** (`force`), the same path an agent takes. Success opens the new issue. While
 * a person types a title, the dialog lists the related items the check finds for it, so a
 * duplicate is seen before it is filed.
 *
 * The project is the shared list's single pick (`MultiSelect`), whose text box narrows the
 * projects as the reader types (`KEY · name`), held while the create is out. Its panel is
 * portalled out of the dialog and stands in the layer over it (`AnchoredPanel`), so its options
 * take the press rather than the backdrop, and Escape and Tab in the list are the list's: they
 * close it and leave the reader on its trigger, inside the dialog, whose own Escape and Tab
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
  const specRef = useRef<MentionFieldHandle | null>(null);
  const dialog = useDialog<HTMLFormElement>({ initialFocusRef: titleRef, onClose, open: true });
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
  // What the draft still lacks, which refuses Create and Create anyway alike; a create already
  // in flight is the other thing that holds them, and that one is each button's `busy`.
  const refusal =
    selectedProject === "" || trimmedTitle === "" ? "Pick a project and write a title." : null;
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
    // Implicit submits must pass the same checks as a button press.
    submit(false);
  };

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onClose} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        {/* The dialog scrolls: the related section grows with what the check finds, and below
            `xl` the dialog is a full-bleed sheet, so without this the Create row - and the
            refusal's Create anyway with it - paints past the bottom edge of a phone window with
            nothing to scroll. The cap at `xl` leaves the wrapper's own `p-4 pt-20` outside it. */}
        <form
          aria-label="Create issue"
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          onSubmit={handleSubmit}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>Create issue</h2>
          <div className={`text-sm font-medium ${textSecondaryOnSurface}`}>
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
              triggerClassName={`mt-1 block min-h-11 w-full rounded-lg border px-3 py-2 text-left text-sm font-normal outline-none ${inputClasses(true)} ${textPrimaryOnSurface}`}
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
          <label className={`block text-sm font-medium ${textSecondaryOnSurface}`}>
            Title
            <input
              {...heldField(held)}
              className={`mt-1 block min-h-11 w-full rounded-lg border px-3 py-2 text-sm font-normal outline-none ${inputClasses(true)}`}
              maxLength={ISSUE_TITLE_MAX}
              onChange={(event) => {
                mutation.forgetUnanswered();
                setTitle(event.target.value);
              }}
              ref={titleRef}
              type="text"
              value={title}
            />
          </label>
          <MentionField
            body={spec}
            className="text-sm"
            fieldRef={specRef}
            held={held}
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
          {showCreateAnyway ? (
            <p className={`text-sm ${textSecondaryOnSurface}`} role="alert">
              {duplicateMessage}
            </p>
          ) : mutation.isError ? (
            <QueryError
              message={
                // A create the reader stopped may have made the issue, and Retry makes that
                // very press again (`retryLast`); Create is a press of its own.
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
          {/* The reason Create and Create anyway refuse, on screen beside the draft it was
              refused over, and the description both buttons carry. */}
          {refusal === null ? null : (
            <p className={`text-right text-xs ${textMutedOnSurface}`} id={refusalId}>
              {refusal}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <button
              className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
              onClick={onClose}
              type="button"
            >
              Cancel
            </button>
            {showCreateAnyway ? (
              <RefusableButton
                busy={held ? "Creating…" : undefined}
                look="secondary"
                onPress={() => submit(true)}
                refusal={refusal}
                refusalShownBy={refusalId}
              >
                Create anyway
              </RefusableButton>
            ) : null}
            <RefusableButton
              busy={held ? "Creating…" : undefined}
              className="min-h-11"
              refusal={refusal}
              refusalShownBy={refusalId}
              type="submit"
            >
              Create
            </RefusableButton>
          </div>
        </form>
      </div>
    </>
  );
}
