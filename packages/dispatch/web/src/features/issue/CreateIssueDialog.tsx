import type { CreateIssueInput, Issue } from "@legion/contracts";
import { ISSUE_TITLE_MAX } from "@legion/contracts/dispatch-api-constants";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button, FIELD_LABEL, Field, Input } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FormEvent,
  type ReactNode,
  useEffect,
  useEffectEvent,
  useId,
  useRef,
  useState,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { ApiError, api, type WriteBounds } from "../../api/client";
import { readFailed } from "../../api/page-error";
import { projectsQuery } from "../../api/queries";
import { armHeldClick, heldField, useHeldThroughAnswer } from "../../components/held-press";
import { ProjectSelect } from "../../components/ProjectSelect";
import { QueryError } from "../../components/QueryError";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { resetTextareaHistory } from "../../hooks/textarea-history";
import { useCloseOnNavigation } from "../../hooks/useDialog";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { useProjectHere } from "../conversation-tree/tree-here";
import { buildIssuePath } from "../refs/page-routes";
import { AppDialogActions } from "../shell/AppDialog";
import { type EarlyWords, useTakeCaret } from "../shell/early-words";
import { ModalForm } from "../shell/ModalForm";
import { writeFailure } from "../writes/keyed-write";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { RelatedItems } from "./RelatedItems";

const createIssue = (input: CreateIssueInput, bounds: WriteBounds): Promise<Issue> =>
  api.createIssue(input, bounds);

export function CreateIssueDialog({
  early,
  onClose,
  createIssue: create = createIssue,
}: {
  early?: EarlyWords;
  onClose: () => void;
  createIssue?: (input: CreateIssueInput, bounds: WriteBounds) => Promise<Issue>;
}): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const titleRef = useRef<HTMLInputElement>(null);
  const specRef = useRef<MentionFieldHandle | null>(null);
  const takeCaret = useTakeCaret(early, titleRef);
  const projects = useQuery(projectsQuery());
  const routeProject = useProjectHere(location.pathname, location.search);
  const [project, setProject] = useState<string | undefined>(undefined);
  const [title, setTitle] = useState(early?.text ?? "");
  const [spec, setSpec] = useState("");
  const [forcedDuplicateMessage, setForcedDuplicateMessage] = useState<string>();
  const submitGuard = useSubmitGuard();
  const [owedTo, setOwedTo] = useState(early?.sendsTo);
  const owed = owedTo !== undefined;
  useCloseOnNavigation(owed, () => setOwedTo(undefined));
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
  const sending = useHeldThroughAnswer(mutation.isPending);
  const held = sending || owed;
  const duplicate =
    mutation.error instanceof ApiError && mutation.error.code === "POSSIBLE_DUPLICATE"
      ? mutation.error
      : undefined;
  const failure = writeFailure(
    mutation,
    "the new issue",
    "made",
    mutation.error instanceof ApiError ? mutation.error.message : "Could not create the issue.",
    duplicate?.message
  );

  const available = projects.data ?? [];
  const selectedProject =
    project ??
    available.find((candidate) => candidate.key === routeProject)?.key ??
    available[0]?.key ??
    "";
  const trimmedTitle = title.trim();
  const refusal =
    selectedProject === "" || trimmedTitle === "" ? "Pick a project and write a title." : null;
  const refused = refusal === null ? undefined : { id: refusalId, words: refusal };
  const forcing = held && mutation.variables?.force === true;
  const noticedDuplicate = duplicate === undefined ? undefined : failure.message;
  const duplicateMessage = forcing && !mutation.isError ? forcedDuplicateMessage : noticedDuplicate;
  const showCreateAnyway = duplicateMessage !== undefined;
  const send = (force: boolean) => {
    submitGuard.guard(() => {
      setForcedDuplicateMessage(force ? noticedDuplicate : undefined);
      mutation.anew(
        {
          project: selectedProject,
          title: trimmedTitle,
          ...(spec.trim() === "" ? {} : { spec }),
          ...(force ? { force } : {}),
        },
        force ? mutation.error : undefined
      );
    });
  };
  const submit = (force: boolean) => {
    if (!held && refusal === null) send(force);
  };
  const sendOwed = useEffectEvent(() => {
    setOwedTo(undefined);
    if (selectedProject === owedTo && refusal === null) send(false);
  });
  const projectsRead = !projects.isPending;
  useEffect(() => {
    if (owed && projectsRead) sendOwed();
  }, [owed, projectsRead]);
  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    submit(false);
  };

  return (
    <ModalForm
      initialFocusRef={titleRef}
      onCancel={onClose}
      onSubmit={handleSubmit}
      title="Create issue"
    >
      <ProjectSelect
        error={readFailed(projects) ? "Could not load projects." : null}
        held={held}
        label="Project"
        loading={projects.isPending}
        onChange={setProject}
        projects={available}
        value={selectedProject}
      />
      {projects.isSuccess && available.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`}>
          No projects yet — create one under Settings first.
        </p>
      ) : null}
      {readFailed(projects) ? (
        <QueryError
          error={projects.error}
          message="Could not load projects."
          onRetry={() => void projects.refetch()}
          reads={[projects]}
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
          ref={takeCaret}
          value={title}
        />
      </Field>
      <MentionField
        body={spec}
        className="text-sm font-normal"
        fieldRef={specRef}
        held={held}
        label="Spec (optional)"
        labelClassName={`block ${FIELD_LABEL}`}
        onChange={(change) => setSpec(change.body)}
        onKeyDown={(event) => submitOnModifiedEnter(event)}
        project={selectedProject}
        start="noteThreeByTouch"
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
          message={failure.message}
          onRetry={
            failure.retryable
              ? () => {
                  if (!held && submitGuard.retryLast(mutation))
                    setForcedDuplicateMessage(undefined);
                }
              : undefined
          }
          retrying={mutation.isPending}
        />
      ) : null}
      {}
      {refusal === null ? null : (
        <p className={`text-right text-xs ${textMutedOnSurface}`} id={refusalId}>
          {refusal}
        </p>
      )}
      <AppDialogActions>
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
      </AppDialogActions>
    </ModalForm>
  );
}
