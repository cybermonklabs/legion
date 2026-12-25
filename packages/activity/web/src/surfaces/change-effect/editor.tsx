import { Button, ErrorText, Field, Input, type InputProps, Label } from "@legion/design/ui";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { type EffectInput, methodRules } from "../../../../server/surfaces/change-effect/contract";
import { type EffectDraft, metricLabels, parseEffectForm, sourceKindLabels } from "./form";

const ruleDefaults: Partial<Record<keyof EffectDraft, string>> = {
  "criteria.minSamples": String(methodRules.minMeasured),
  "criteria.maxMissingPercent": "10",
};
type FieldName = keyof EffectDraft;
type ChoiceName = "changeKind" | "metric" | "criteria.sourceKind";
type TextName = Exclude<FieldName, ChoiceName>;
type Errors = Partial<Record<FieldName, string>>;

type FieldSpec = Pick<InputProps, "type" | "required" | "step" | "min" | "max" | "placeholder"> & {
  label: string;
  description?: string;
  invalid: string;
};
const utcExample = "YYYY-MM-DDThh:mm:ssZ";
const utcField = {
  required: true,
  placeholder: utcExample,
  invalid: "Enter a UTC time ending in Z.",
};
const fields: Record<TextName, FieldSpec> = {
  repository: {
    label: "Repository",
    required: true,
    placeholder: "owner/repo",
    invalid: "Enter the repository as owner/repo.",
  },
  changeAt: { label: "Change time (UTC)", ...utcField },
  revision: {
    label: "Git revision",
    required: true,
    invalid: "Enter the full 40-character Git commit ID.",
  },
  number: {
    label: "Pull request number (optional)",
    type: "number",
    min: 1,
    invalid: "Enter a positive whole number.",
  },
  destination: {
    label: "Intended destination",
    required: true,
    placeholder: "program:api, production, or refs/heads/main",
    description:
      "Use program: for a Dispatch deploy. Otherwise enter a GitHub environment or a full branch ref.",
    invalid: "Enter a complete destination.",
  },
  destinationWorkflow: {
    label: "Destination workflow",
    description:
      "A push workflow that shows the revision on the branch. Leave blank to use the measured workflow.",
    placeholder: "Path under .github/workflows/",
    invalid: "Enter a YAML file path under .github/workflows/.",
  },
  workflow: {
    label: "Measured workflow",
    description: "Required for workflow duration.",
    placeholder: "Path under .github/workflows/",
    invalid: "Enter a YAML file path under .github/workflows/.",
  },
  workflowEvent: {
    label: "Workflow event",
    required: true,
    placeholder: "push or pull_request",
    invalid: "Enter the GitHub event that starts the workflow.",
  },
  workflowBranch: {
    label: "Workflow head branch (optional)",
    description: "Leave blank to include all head branches.",
    placeholder: "All branches",
    invalid: "Enter one exact GitHub head branch, or leave this blank.",
  },
  "baseline.from": { label: "Baseline start", ...utcField },
  "baseline.to": {
    label: "Baseline end",
    ...utcField,
    invalid: "End the baseline after it starts.",
  },
  "comparison.from": { label: "Comparison start", ...utcField },
  "comparison.to": {
    label: "Comparison end",
    ...utcField,
    invalid: "End the comparison after it starts.",
  },
  cutoff: { label: "Evidence cutoff", ...utcField },
  "criteria.medianPercent": {
    label: "Median limit (% of baseline)",
    type: "number",
    step: "any",
    invalid: "Enter a percentage greater than zero.",
  },
  "criteria.medianMinutes": {
    label: "Median limit (minutes)",
    type: "number",
    step: "any",
    min: 0,
    invalid: "Enter zero or more minutes.",
  },
  "criteria.p90Percent": {
    label: "90th percentile limit (% of baseline)",
    type: "number",
    step: "any",
    description: "Use 100% to require no increase.",
    invalid: "Enter a percentage greater than zero.",
  },
  "criteria.p90Minutes": {
    label: "90th percentile limit (minutes)",
    type: "number",
    step: "any",
    min: 0,
    invalid: "Enter zero or more minutes.",
  },
  "criteria.minSamples": {
    label: "Minimum measured per window",
    type: "number",
    min: methodRules.minMeasured,
    required: true,
    description: `At least ${methodRules.minMeasured}, the method's floor.`,
    invalid: `Enter a whole number of ${methodRules.minMeasured} or more.`,
  },
  "criteria.maxMissingPercent": {
    label: "Maximum missing per window (%)",
    type: "number",
    step: "any",
    min: 0,
    required: true,
    invalid: "Enter a percentage from zero to less than 100.",
  },
  "criteria.source": {
    label: "Criteria link",
    type: "url",
    description:
      "Required for criteria from the change record. The page labels it the change record only when a selected pull request is this link or names it.",
    placeholder: "https://…",
    invalid: "Enter an HTTPS link to the criteria.",
  },
};

const choiceErrors = {
  changeKind: "Choose Merge or Deploy.",
  metric: "Choose a measure.",
  "criteria.sourceKind": "Choose where the criteria came from.",
};

function Choice({
  name,
  label,
  value,
  error,
  options,
  onChange,
}: {
  name: ChoiceName;
  label: string;
  value: string;
  error?: string;
  options: Record<string, string>;
  onChange: (value: string) => void;
}) {
  const id = useId();
  const errorId = `${id}-error`;
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <Label htmlFor={id}>{label}</Label>
      <select
        id={id}
        name={name}
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
        required
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? errorId : undefined}
        data-design-focus=""
        className="h-9 w-full rounded-md border border-border-strong bg-bg px-2 text-sm text-text aria-invalid:border-danger md:h-7"
      >
        <option value="" disabled>
          Choose {label.toLowerCase()}
        </option>
        {Object.entries(options).map(([key, title]) => (
          <option key={key} value={key}>
            {title}
          </option>
        ))}
      </select>
      {error && <ErrorText id={errorId}>{error}</ErrorText>}
    </div>
  );
}

function issueField(path: PropertyKey[]): FieldName {
  const name = path.join(".");
  if (name === "baseline" || name === "comparison") return `${name}.to`;
  if (name === "criteria") return "criteria.medianPercent";
  return name as FieldName;
}

const legend = "mb-2 text-sm font-semibold";
const grid = "grid gap-x-4 gap-y-3 sm:grid-cols-2 lg:grid-cols-3";

export function EffectEditor({
  draft,
  workflows,
  pending,
  compare,
}: {
  draft: EffectDraft;
  workflows: readonly string[];
  pending: boolean;
  compare: (input: EffectInput) => void;
}) {
  const workflowList = useId();
  const form = useRef<HTMLFormElement>(null);
  const [errors, setErrors] = useState<Errors>({});
  const [changeKind, setChangeKind] = useState(draft.changeKind ?? "");
  const [metric, setMetric] = useState(draft.metric ?? "workflow-duration");
  const [sourceKind, setSourceKind] = useState(draft["criteria.sourceKind"] ?? "reader");
  const workflowDuration = metric === "workflow-duration";

  useEffect(() => {
    const first = Object.keys(errors)[0];
    const control = first ? form.current?.elements.namedItem(first) : undefined;
    if (control instanceof HTMLElement) control.focus();
  }, [errors]);

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const result = parseEffectForm(new FormData(event.currentTarget));
    if (result.success) {
      setErrors({});
      compare(result.data);
      return;
    }
    const next: Errors = {};
    for (const issue of result.error.issues) {
      const name = issueField(issue.path);
      next[name] ??=
        issue.code === "custom" && issue.message !== "Invalid input"
          ? issue.message
          : name === "changeKind" || name === "metric" || name === "criteria.sourceKind"
            ? choiceErrors[name]
            : (fields[name]?.invalid ?? "Check this value.");
    }
    setErrors(next);
  }

  function field(name: TextName, overrides?: Pick<InputProps, "disabled" | "required" | "list">) {
    const { label, description, invalid: _invalid, ...input } = fields[name];
    return (
      <Field label={label} description={description} error={errors[name]}>
        <Input
          {...input}
          {...overrides}
          name={name}
          defaultValue={draft[name] ?? ruleDefaults[name]}
        />
      </Field>
    );
  }

  return (
    <form
      ref={form}
      onSubmit={submit}
      className="grid gap-5 max-sm:[&_input]:text-base max-sm:[&_select]:text-base"
    >
      <fieldset className="min-w-0">
        <legend className={legend}>Change and destination</legend>
        <div className={grid}>
          {field("repository")}
          <Choice
            name="changeKind"
            label="Change kind"
            options={{ merge: "Merge", deploy: "Deploy" }}
            value={changeKind}
            onChange={setChangeKind}
            error={errors.changeKind}
          />
          {field("changeAt")}
          {field("revision")}
          {field("number")}
          {field("destination")}
          {field("destinationWorkflow", workflows.length > 0 ? { list: workflowList } : undefined)}
        </div>
      </fieldset>
      <fieldset className="min-w-0">
        <legend className={legend}>Measure</legend>
        <div className={grid}>
          <Choice
            name="metric"
            label="Measure"
            options={metricLabels}
            value={metric}
            onChange={setMetric}
            error={errors.metric}
          />
          <div hidden={!workflowDuration} className={workflowDuration ? "contents" : undefined}>
            {field("workflow", {
              disabled: !workflowDuration,
              ...(workflows.length > 0 && { list: workflowList }),
            })}
            {field("workflowEvent", { disabled: !workflowDuration })}
            {field("workflowBranch", { disabled: !workflowDuration })}
          </div>
          {workflows.length > 0 && (
            <datalist id={workflowList}>
              {workflows.map((path) => (
                <option key={path} value={path} />
              ))}
            </datalist>
          )}
        </div>
      </fieldset>
      <fieldset className="min-w-0">
        <legend className={legend}>Windows and cutoff (UTC)</legend>
        <p className="mb-3 text-sm text-text-muted">
          Each window includes the start and excludes the end. Set the cutoff after the change, at
          least a few minutes after the comparison ends, and not in the future. The store must show
          runs received after each window to count the window as complete.
        </p>
        <div className="grid gap-x-4 gap-y-3 sm:grid-cols-2">
          {field("baseline.from")}
          {field("baseline.to")}
          {field("comparison.from")}
          {field("comparison.to")}
          {field("cutoff")}
        </div>
      </fieldset>
      <fieldset className="min-w-0">
        <legend className={legend}>Criteria</legend>
        <p className="mb-3 text-sm text-text-muted">
          Enter at least one duration limit. If you set both median limits, either can pass. Each
          stated 90th percentile limit must pass.
        </p>
        <div className={grid}>
          {field("criteria.medianPercent")}
          {field("criteria.medianMinutes")}
          {field("criteria.p90Percent")}
          {field("criteria.p90Minutes")}
          {field("criteria.minSamples")}
          {field("criteria.maxMissingPercent")}
          <Choice
            name="criteria.sourceKind"
            label="Who set the criteria?"
            options={sourceKindLabels}
            value={sourceKind}
            onChange={setSourceKind}
            error={errors["criteria.sourceKind"]}
          />
          {field("criteria.source", { required: sourceKind === "change-record" })}
        </div>
      </fieldset>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 border-t border-border pt-3">
        <Button variant="primary" type="submit" pending={pending}>
          Compare
        </Button>
        {Object.keys(errors).length > 0 && (
          <p className="text-sm text-danger" role="alert">
            Correct the marked fields and compare again.
          </p>
        )}
      </div>
    </form>
  );
}
