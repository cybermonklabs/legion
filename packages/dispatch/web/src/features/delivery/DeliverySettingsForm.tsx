import { GITHUB_REPOSITORY_NAME_PATTERN } from "@legion/contracts/github-repository-names";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useId, useState } from "react";

import { api, apiErrorMessage } from "../../api/client";
import { deliverySettingsQuery } from "../../api/queries";
import { isLiveQuery } from "../../api/query-refresh";
import type { DeliverySettings, DeliverySettingsInput } from "../../api/types";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldField, heldOrDisabled } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useHoldUntilDrawn } from "../../components/useHoldUntilDrawn";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { compareTimestamps } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault } from "../../theme/shell-classes";
import { useTextareaHistory } from "../conversation/textarea-history";
import { settingsFieldLabel, settingsMonoInput, settingsSubmitButton } from "../settings/classes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";
import { DELIVERY_TIMELINE_NOT_LOADED } from "./delivery-words";

const SEPARATOR_CHARACTERS = String.raw`\s,`;

const LIST_SEPARATOR = new RegExp(`[${SEPARATOR_CHARACTERS}]+`);

const LIST_ENTRY_CHARACTER = new RegExp(`[^${SEPARATOR_CHARACTERS}]`);

function listEntries(text: string): string[] {
  return text.split(LIST_SEPARATOR).filter(Boolean);
}

function lineEntries(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
}

function textOrEmpty(text: string): string {
  return text.trim() === "" ? "" : text;
}

function listOrEmpty(text: string): string {
  return LIST_ENTRY_CHARACTER.test(text) ? text : "";
}

function textOrNull(text: string): string | null {
  const trimmed = text.trim();
  return trimmed === "" ? null : trimmed;
}

interface Draft {
  deploy_repo: string;
  deploy_workflow_path: string;
  production_job_names: string;
  production_apply_step_name: string;
  staging_e2e_job_name: string;
  staging_apply_job_name: string;
  pr_checks_rollup_job_name: string;
  pr_checks_workflow_path: string;
  population_authors: string;
  excluded_repos: string;
}

function recordDraft(record: DeliverySettings | null): Draft {
  return {
    deploy_repo: record?.deploy_repo ?? "",
    deploy_workflow_path: record?.deploy_workflow_path ?? "",
    excluded_repos: record?.excluded_repos?.join("\n") ?? "",
    population_authors: record?.population_authors?.join("\n") ?? "",
    pr_checks_workflow_path: record?.pr_checks_workflow_path ?? "",
    production_job_names: record?.production_job_names?.join("\n") ?? "",
    production_apply_step_name: record?.production_apply_step_name ?? "",
    pr_checks_rollup_job_name: record?.pr_checks_rollup_job_name ?? "",
    staging_apply_job_name: record?.staging_apply_job_name ?? "",
    staging_e2e_job_name: record?.staging_e2e_job_name ?? "",
  };
}

function laterRecord(
  held: DeliverySettings | null | undefined,
  other: DeliverySettings | null | undefined
): DeliverySettings | null {
  if (other == null) return held ?? null;
  if (held == null) return other;
  return compareTimestamps(other.updated_at, held.updated_at) >= 0 ? other : held;
}

function changedFields(next: Draft, stored: Draft): Partial<Draft> {
  const changed: Partial<Draft> = {};
  for (const field of Object.keys(next) as (keyof Draft)[]) {
    if (next[field] !== stored[field]) changed[field] = next[field];
  }
  return changed;
}

function stillSent(sent: Partial<Draft>, edited: Partial<Draft>): Partial<Draft> {
  const kept: Partial<Draft> = {};
  for (const field of Object.keys(sent) as (keyof Draft)[]) {
    if (edited[field] === sent[field]) kept[field] = sent[field];
  }
  return kept;
}

interface Changes {
  readonly edited: Partial<Draft>;
  readonly sent: { readonly fields: Partial<Draft>; readonly save: object } | null;
}

const NO_CHANGES: Changes = { edited: {}, sent: null };

function retired(changes: Changes, save: object): Changes {
  if (changes.sent?.save !== save) return changes;
  const edited = { ...changes.edited };
  for (const field of Object.keys(changes.sent.fields) as (keyof Draft)[]) delete edited[field];
  return { edited, sent: null };
}

const PIPELINE_JOB_FIELDS = [
  {
    key: "staging_e2e_job_name",
    label: "Staging end-to-end job",
    placeholder: "The staging end-to-end job, as a deploy run lists it (optional)",
  },
  {
    key: "staging_apply_job_name",
    label: "Staging deploy job",
    placeholder: "The staging deploy job (optional)",
  },
  {
    key: "pr_checks_rollup_job_name",
    label: "PR checks roll-up job",
    placeholder: "The PR-checks roll-up job the failing-jobs table leaves out (optional)",
  },
] as const;

interface DeliverySettingsFormProps {
  readonly initial?: DeliverySettings | null;
}

const DELIVERY_SETTINGS_NOT_LOADED = "Couldn't load the delivery settings.";

export function DeliverySettingsForm({ initial }: DeliverySettingsFormProps): ReactNode {
  const settings = useQuery({ ...deliverySettingsQuery(), enabled: initial === undefined });
  let record = initial;
  if (record === undefined) {
    if (settings.isPending) {
      return <p className={`mt-6 ${textMutedOnCanvas}`}>Loading delivery settings…</p>;
    }
    if (settings.isError) {
      return (
        <div className="mt-6">
          <QueryError
            message={DELIVERY_SETTINGS_NOT_LOADED}
            onRetry={() => void settings.refetch()}
            retrying={settings.isFetching}
          />
        </div>
      );
    }
    record = settings.data;
  }
  return <DeliverySettingsFields record={record} replacedByCaller={initial !== undefined} />;
}

function DeliverySettingsFields({
  record,
  replacedByCaller,
}: {
  record: DeliverySettings | null;
  replacedByCaller: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const id = useId();
  const submitGuard = useSubmitGuard();
  const cached = useQuery({ ...deliverySettingsQuery(), enabled: false }).data;
  const written = laterRecord(record, cached);
  const stored = recordDraft(written);
  const [changes, setChanges] = useState<Changes>(NO_CHANGES);
  const { edited, sent } = changes;
  const kept = changedFields({ ...stored, ...edited }, stored);
  if (Object.keys(kept).length !== Object.keys(edited).length) {
    setChanges({ edited: kept, sent: sent && { ...sent, fields: stillSent(sent.fields, kept) } });
  }
  const draft: Draft = { ...stored, ...edited };
  const setDraft = (next: Draft) => {
    const changed = changedFields(next, stored);
    setChanges({
      edited: changed,
      sent: sent && { ...sent, fields: stillSent(sent.fields, changed) },
    });
  };
  const writeJobs = (text: string) =>
    setDraft({ ...draft, production_job_names: textOrEmpty(text) });
  const writeAuthors = (text: string) =>
    setDraft({ ...draft, population_authors: listOrEmpty(text) });
  const writeExcluded = (text: string) => setDraft({ ...draft, excluded_repos: text });
  const jobsBox = useTextareaHistory({
    normalize: textOrEmpty,
    value: draft.production_job_names,
    write: writeJobs,
  });
  const authorsBox = useTextareaHistory({
    normalize: listOrEmpty,
    value: draft.population_authors,
    write: writeAuthors,
  });
  const excludedBox = useTextareaHistory({ value: draft.excluded_repos, write: writeExcluded });
  const version = record?.updated_at ?? null;
  const [pressedOver, setPressedOver] = useState(version);
  const [drawing, holdUntilDrawn, undrawn] = useHoldUntilDrawn(version);
  const save = useKeyedWrite({
    method: "PUT",
    write: (input: DeliverySettingsInput, bounds) => api.putDeliverySettings(input, bounds),
    inline: true,
    label: () => "Delivery settings saved",
    onSettled: () => submitGuard.release(),
    onMutate: pressOfWrite,
    onSuccess: (saved, input, press: WritePress) => {
      if (saved !== null) {
        queryClient.setQueryData(deliverySettingsQuery().queryKey, (current) =>
          laterRecord(current, saved)
        );
        setChanges((current) => retired(current, input));
      }
      if (replacedByCaller) holdUntilDrawn(press);
      void queryClient.invalidateQueries({ queryKey: deliverySettingsQuery().queryKey });
      void queryClient.invalidateQueries({
        queryKey: ["delivery"],
        predicate: (query) => !isLiveQuery(query),
      });
    },
  });
  const held = save.isPending || drawing;
  const refused = useRefusalOfSubject(save, () => pressedOver === version);
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (held) return;
    submitGuard.guard(() => {
      setPressedOver(version);
      const input: DeliverySettingsInput = {
        deploy_repo: draft.deploy_repo,
        deploy_workflow_path: draft.deploy_workflow_path.trim(),
        excluded_repos: listEntries(draft.excluded_repos),
        population_authors: listEntries(draft.population_authors),
        pr_checks_workflow_path: draft.pr_checks_workflow_path.trim(),
        production_job_names: lineEntries(draft.production_job_names),
        production_apply_step_name: textOrNull(draft.production_apply_step_name),
        pr_checks_rollup_job_name: textOrNull(draft.pr_checks_rollup_job_name),
        staging_apply_job_name: textOrNull(draft.staging_apply_job_name),
        staging_e2e_job_name: textOrNull(draft.staging_e2e_job_name),
      };
      setChanges({ edited, sent: { fields: edited, save: input } });
      save.mutate(input, {
        onError: () =>
          setChanges((current) =>
            current.sent?.save === input ? { ...current, sent: null } : current
          ),
      });
    });
  };

  return (
    <>
      <form className={`mt-6 grid gap-4 rounded-xl border p-4 ${borderDefault}`} onSubmit={submit}>
        <fieldset className="grid min-w-0 items-start gap-4 sm:grid-cols-2">
          <label className={settingsFieldLabel} htmlFor={`${id}-deploy-repo`}>
            Deploy repository
            <input
              {...heldField(held)}
              className={settingsMonoInput}
              id={`${id}-deploy-repo`}
              onChange={(event) => setDraft({ ...draft, deploy_repo: event.target.value })}
              pattern={GITHUB_REPOSITORY_NAME_PATTERN}
              placeholder="owner/repo"
              required
              title={draft.deploy_repo === "" ? undefined : draft.deploy_repo}
              value={draft.deploy_repo}
            />
          </label>
          <label className={settingsFieldLabel} htmlFor={`${id}-deploy-workflow`}>
            Deploy workflow
            <input
              {...heldField(held)}
              className={settingsMonoInput}
              id={`${id}-deploy-workflow`}
              onChange={(event) =>
                setDraft({ ...draft, deploy_workflow_path: textOrEmpty(event.target.value) })
              }
              placeholder=".github/workflows/<deploy>.yml"
              required
              title={draft.deploy_workflow_path === "" ? undefined : draft.deploy_workflow_path}
              value={draft.deploy_workflow_path}
            />
          </label>
          <div className="grid gap-1">
            <label className={settingsFieldLabel} htmlFor={`${id}-production-jobs`}>
              Production jobs
              {}
              <textarea
                {...heldField(held)}
                aria-describedby={`${id}-production-jobs-hint`}
                className={settingsMonoInput}
                id={`${id}-production-jobs`}
                onChange={(event) => writeJobs(event.target.value)}
                placeholder="One job name per line, as a deploy run lists it"
                ref={jobsBox}
                required
                rows={2}
                value={draft.production_job_names}
              />
            </label>
            <p className={`text-xs ${textMutedOnCanvas}`} id={`${id}-production-jobs-hint`}>
              The jobs whose success counts as a production deploy, one per line, named as a run
              lists each: a reusable workflow&apos;s job reads &lt;caller&gt; / &lt;job&gt;. After a
              rename, keep the old name beside the new so history still counts.
            </p>
          </div>
          <div className="grid gap-1">
            <label className={settingsFieldLabel} htmlFor={`${id}-production-apply-step`}>
              Production apply step
              <input
                {...heldField(held)}
                aria-describedby={`${id}-production-apply-step-hint`}
                className={settingsMonoInput}
                id={`${id}-production-apply-step`}
                onChange={(event) =>
                  setDraft({ ...draft, production_apply_step_name: event.target.value })
                }
                placeholder="The step whose success means the job applied (optional)"
                title={
                  draft.production_apply_step_name === ""
                    ? undefined
                    : draft.production_apply_step_name
                }
                value={draft.production_apply_step_name}
              />
            </label>
            <p className={`text-xs ${textMutedOnCanvas}`} id={`${id}-production-apply-step-hint`}>
              Named as GitHub lists the job&apos;s step. Set, a production job that succeeds without
              this step succeeding is not a deploy.
            </p>
          </div>
          {PIPELINE_JOB_FIELDS.map(({ key, label, placeholder }) => (
            <label className={settingsFieldLabel} htmlFor={`${id}-${key}`} key={key}>
              {label}
              <input
                {...heldField(held)}
                aria-describedby={`${id}-pipeline-jobs-hint`}
                className={settingsMonoInput}
                id={`${id}-${key}`}
                onChange={(event) => setDraft({ ...draft, [key]: event.target.value })}
                placeholder={placeholder}
                title={draft[key] === "" ? undefined : draft[key]}
                value={draft[key]}
              />
            </label>
          ))}
          <p className={`text-xs ${textMutedOnCanvas}`} id={`${id}-pipeline-jobs-hint`}>
            Leave empty if the pipeline has no such step. With no roll-up job the failing-jobs count
            leaves nothing out.
          </p>
          <label className={settingsFieldLabel} htmlFor={`${id}-pr-checks-workflow`}>
            PR checks workflow
            <input
              {...heldField(held)}
              className={settingsMonoInput}
              id={`${id}-pr-checks-workflow`}
              onChange={(event) =>
                setDraft({ ...draft, pr_checks_workflow_path: textOrEmpty(event.target.value) })
              }
              placeholder=".github/workflows/<checks>.yml"
              required
              title={
                draft.pr_checks_workflow_path === "" ? undefined : draft.pr_checks_workflow_path
              }
              value={draft.pr_checks_workflow_path}
            />
          </label>
          <div className="grid gap-1">
            <label className={settingsFieldLabel} htmlFor={`${id}-population-authors`}>
              Population authors
              {}
              <textarea
                {...heldField(held)}
                aria-describedby={`${id}-population-authors-hint`}
                className={settingsMonoInput}
                id={`${id}-population-authors`}
                onChange={(event) => writeAuthors(event.target.value)}
                placeholder="One GitHub login per line"
                ref={authorsBox}
                required
                rows={4}
                value={draft.population_authors}
              />
            </label>
            <p className={`text-xs ${textMutedOnCanvas}`} id={`${id}-population-authors-hint`}>
              Whose merged pull requests count, as GitHub spells each login: an App's ends in [bot].
            </p>
          </div>
          <div className="grid gap-1">
            <label className={settingsFieldLabel} htmlFor={`${id}-excluded-repos`}>
              Excluded repositories
              {}
              <textarea
                {...heldField(held)}
                aria-describedby={`${id}-excluded-repos-hint`}
                className={settingsMonoInput}
                id={`${id}-excluded-repos`}
                onChange={(event) => writeExcluded(event.target.value)}
                placeholder="One owner/repo per line"
                ref={excludedBox}
                rows={4}
                value={draft.excluded_repos}
              />
            </label>
            <p className={`text-xs ${textMutedOnCanvas}`} id={`${id}-excluded-repos-hint`}>
              Repositories whose merged pull requests never count, as GitHub spells each owner/repo,
              capitals included.
            </p>
          </div>
        </fieldset>
        <button
          {...heldOrDisabled(held, false)}
          className={`justify-self-start ${settingsSubmitButton}`}
          type="submit"
        >
          Save delivery settings
        </button>
      </form>
      {refused ? (
        <div className="mt-4">
          {}
          <QueryError
            message={
              save.error instanceof SendStoppedError
                ? stoppedWriteNote("the delivery settings", "saved", {
                    anew: "Save delivery settings sends what the form holds now.",
                  })
                : apiErrorMessage(save.error, "Couldn't save the delivery settings.")
            }
          />
        </div>
      ) : undrawn === undefined ? null : (
        <div className="mt-4">
          {}
          <QueryError message={`${DELIVERY_TIMELINE_NOT_LOADED} ${undrawn}.`} />
        </div>
      )}
    </>
  );
}
