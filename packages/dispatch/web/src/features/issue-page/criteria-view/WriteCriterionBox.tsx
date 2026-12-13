import { type ReactNode, useEffect, useId, useLayoutEffect, useReducer, useRef } from "react";

import { ApiError, RequestTimeoutError } from "../../../api/client";
import { pageFailedText, pageField, pageHeaderControl } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { SendStoppedError } from "../../writes/keyed-write";
import type { OutlineNode } from "../outline/outline-source";
import { authorText, pageChrome } from "../page-structure";
import {
  type CreatedCriterion,
  type CriterionCreationTransport,
  type CriterionLanding,
  type CriterionWriteGateInput,
  canWriteCriterion,
  criterionNodeAuthor,
  criterionWriteReducer,
  INITIAL_CRITERION_WRITE_STATE,
} from "./criteria-model";

export interface WriteCriterionBoxProps extends Omit<CriterionWriteGateInput, "targetKind"> {
  readonly target: OutlineNode;
  readonly focused: boolean;
  /** Refresh the authoritative Spec version and approval together after creation. Do not
   * locally advance a version or label an approval Changed since without those reads. */
  readonly rereadSpecAndApproval: (issueKey: string) => Promise<unknown>;
  /** Reveal the new node with all preceding children, unfolding reader folds and loading a
   * named later page when needed. Resolve with its mounted row, not an uncommitted React ref.
   * This and rereadSpecAndApproval must share the host's at-most-two open-view re-reads. */
  readonly revealCriterion: (landing: CriterionLanding) => Promise<HTMLElement>;
  readonly onWriteOnIssue: (draft: string) => void;
}

/** An unbound native writer needs no fallback callbacks, because it admits no writing box. */
export type UnboundCriterionBoxProps = Pick<
  WriteCriterionBoxProps,
  "focused" | "issueKey" | "ownerMode" | "target" | "targetIssue"
> & { readonly transport: undefined };

/** D1 is checked before mounting the composer. No native transport means no control, no first
 * load request, and no document-text fallback, including after the owner or target changes. */
export function WriteCriterionBox(
  props: WriteCriterionBoxProps | UnboundCriterionBoxProps
): ReactNode {
  if (props.transport === undefined) return null;
  if (props.target.issue !== undefined && props.target.issue !== props.targetIssue) return null;
  const gate = canWriteCriterion({ ...props, targetKind: props.target.kind });
  return gate.writable ? (
    <EligibleWriteCriterionBox
      {...props}
      key={JSON.stringify([props.issueKey, props.targetIssue, props.target.id])}
      transport={gate.transport}
    />
  ) : null;
}

function reasonOf(error: unknown): string {
  return error instanceof Error
    ? error.message
    : typeof error === "string"
      ? error
      : "The criterion could not be written.";
}

function EligibleWriteCriterionBox({
  focused,
  issueKey,
  onWriteOnIssue,
  rereadSpecAndApproval,
  revealCriterion,
  target,
  transport,
}: WriteCriterionBoxProps & { readonly transport: CriterionCreationTransport }): ReactNode {
  const [state, dispatch] = useReducer(criterionWriteReducer, INITIAL_CRITERION_WRITE_STATE);
  const author = criterionNodeAuthor(target);
  const names = useAgentText(author?.kind, author?.id);
  const id = useId();
  const form = useRef<HTMLFormElement>(null);
  const textarea = useRef<HTMLTextAreaElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const sending = useRef(false);
  const mounted = useRef(true);
  const open =
    state.phase === "criterion/write-draft" ||
    state.phase === "criterion/write-pending" ||
    state.phase === "criterion/write-refused";
  const pending = state.phase === "criterion/write-pending";
  const authorName = author === undefined ? "Author unknown" : names.author(author);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (open) textarea.current?.focus();
  }, [open]);

  useEffect(() => {
    if (!open || pending) return;
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || !form.current?.contains(document.activeElement)) return;
      event.preventDefault();
      event.stopPropagation();
      dispatch({ type: "close" });
      trigger.current?.closest<HTMLElement>("[data-node-row]")?.focus();
    };
    document.addEventListener("keydown", onEscape);
    return () => document.removeEventListener("keydown", onEscape);
  }, [open, pending]);

  const send = async () => {
    if (sending.current || pending) return;
    const next = criterionWriteReducer(state, { type: "submit" });
    dispatch({ type: "submit" });
    if (next.phase !== "criterion/write-pending") return;
    sending.current = true;
    let created: CreatedCriterion | undefined;
    let notice: string | undefined;
    try {
      const answer = await transport.createCriterion({
        issueKey,
        parentId: target.id,
        type: "criterion",
        text: next.draft,
      });
      if (!mounted.current) return;
      if (answer.kind === "refused") {
        dispatch({ ...answer, type: "refused" });
        return;
      }
      created = answer.criterion;
      const [context, revealed] = await Promise.allSettled([
        rereadSpecAndApproval(issueKey),
        revealCriterion({ ...created, issueKey, parentId: target.id, reason: "write" }),
      ]);
      if (!mounted.current) return;
      if (revealed.status === "fulfilled") {
        revealed.value.focus({ preventScroll: true });
        revealed.value.scrollIntoView?.({ block: "nearest" });
      }
      const failed =
        context.status === "rejected"
          ? context
          : revealed.status === "rejected"
            ? revealed
            : undefined;
      if (failed !== undefined)
        notice = `Criterion created. Updated context could not be read. ${reasonOf(failed.reason)}`;
    } catch (error) {
      if (!mounted.current) return;
      if (created === undefined) {
        dispatch({
          type: "refused",
          reason: reasonOf(error),
          ...(error instanceof ApiError && error.code !== undefined ? { code: error.code } : {}),
          retryable: error instanceof SendStoppedError || error instanceof RequestTimeoutError,
        });
      } else {
        // A read failure after an acknowledged write is not a refused create or a reason to
        // submit the same words as a second criterion.
        notice = `Criterion created. Updated context could not be read. ${reasonOf(error)}`;
      }
    } finally {
      sending.current = false;
      if (created !== undefined && mounted.current) {
        dispatch({
          type: "succeeded",
          criterion: created,
          ...(notice === undefined ? {} : { notice }),
        });
      }
    }
  };

  return (
    <div className="min-w-0" data-criterion-write-state={state.phase}>
      <button
        aria-controls={id}
        aria-expanded={open}
        className={pageHeaderControl}
        hidden={!focused || open}
        onClick={() => dispatch({ type: "open" })}
        ref={trigger}
        type="button"
        {...pageChrome}
      >
        Write a criterion
      </button>
      {open ? (
        <form
          aria-busy={pending}
          aria-describedby={`${id}-target ${id}-notify`}
          aria-label="Write a criterion"
          className="flex min-w-0 flex-col gap-2"
          data-criterion-composer=""
          data-pending={pending ? "true" : undefined}
          id={id}
          onSubmit={(event) => {
            event.preventDefault();
            void send();
          }}
          ref={form}
        >
          <p id={`${id}-target`} {...pageChrome}>
            Write a criterion under <span {...authorText}>{authorName}</span>&apos;s {target.kind}.
          </p>
          <p className={pageMutedText} id={`${id}-notify`} {...pageChrome}>
            A criterion notifies nobody.
          </p>
          <label htmlFor={`${id}-words`} {...pageChrome}>
            Criterion
          </label>
          <textarea
            aria-describedby={
              state.phase === "criterion/write-refused" ? `${id}-status` : undefined
            }
            className={`min-h-24 w-full rounded-md border p-2 ${pageField}`}
            id={`${id}-words`}
            onChange={(event) => dispatch({ type: "change", draft: event.currentTarget.value })}
            readOnly={pending}
            ref={textarea}
            value={state.draft}
            {...authorText}
          />
          {pending || state.phase === "criterion/write-refused" ? (
            <p
              className={state.phase === "criterion/write-refused" ? pageFailedText : pageMutedText}
              data-criterion-refusal={
                state.phase === "criterion/write-refused" ? state.code : undefined
              }
              id={`${id}-status`}
              role="status"
              {...pageChrome}
            >
              {state.phase === "criterion/write-refused" ? state.reason : "Writing criterion…"}
            </p>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <button
              className={pageHeaderControl}
              disabled={pending}
              onClick={() => {
                onWriteOnIssue(state.draft);
                dispatch({ type: "close" });
              }}
              type="button"
              {...pageChrome}
            >
              Write on the issue instead
            </button>
            <button
              className={pageHeaderControl}
              disabled={pending}
              onClick={() => {
                dispatch({ type: "close" });
                trigger.current?.closest<HTMLElement>("[data-node-row]")?.focus();
              }}
              type="button"
              {...pageChrome}
            >
              Cancel
            </button>
            <button className={pageHeaderControl} disabled={pending} type="submit" {...pageChrome}>
              {state.phase === "criterion/write-refused" && state.retryable
                ? "Retry"
                : "Write criterion"}
            </button>
          </div>
        </form>
      ) : null}
      {state.phase === "criterion/write-success" ? (
        <p role="status" {...pageChrome}>
          {state.notice ?? "Criterion written."}
        </p>
      ) : null}
    </div>
  );
}
