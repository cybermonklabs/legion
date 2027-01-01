import type { UndoField } from "@legion/contracts/dispatch-api-v2";
import {
  Button,
  Checkbox,
  DisclosureButton,
  ErrorText,
  Field,
  Icon,
  Input,
  Label,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Textarea,
} from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type Ref,
  type RefObject,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { usersQuery } from "../../../api/queries";
import type { GoingBlockData } from "../../../api/types";
import { StatusMark } from "../../../components/list/status";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { copyText } from "../../../lib/clipboard";
import { clockWords } from "../../../lib/clock-words";
import {
  badgeHigh,
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  inlineWarningText,
  successText,
  textPrimaryOnSurface,
  trustWarningBorder,
} from "../../../theme/classes";
import {
  badgeBlocking,
  borderDefault,
  calloutDangerBg,
  dangerText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { IssueLabels } from "../../issue/IssueLabels";
import { laneLabel, statusText } from "../../project/board-model";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { issueKeyPattern } from "../../refs/page-routes";
import { PlainText } from "../../refs/plain-text";
import { issueSummaryQuery } from "../../refs/reference-target";
import { buildReferencePath } from "../../refs/routes";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { AnswerBlocks } from "../blocks/AnswerBlock";
import { type ApprovalMode, MODE_LABELS } from "../RunControls";
import type { ValueEdits } from "./call-values";
import { Sparkle } from "./DoRow";
import { type Editor, listedWords, rowEditors, rowProject } from "./plan-edits";
import {
  CHIP,
  ChangeLine,
  Chip,
  IssueKey,
  type MARK_PATHS,
  MarkIcon,
  Parts,
  PartView,
  QUIET_CHIP,
  Spinner,
} from "./plan-parts";
import {
  approveHeld,
  approveWords,
  inReview,
  isTicked,
  PLAN_TICK_ATTRIBUTE,
  rowEdited,
  type Ticks,
} from "./plan-review";
import {
  cannotUndo,
  type DiffLine,
  endsSomething,
  fieldLabel,
  type Part,
  partsText,
  planCount,
  planTitle,
  type RowBody,
  type RowEdits,
  type RowView,
  reviewWaitWords,
  rowView,
  specLead,
  type ValueChange,
  type ValueView,
} from "./plan-rows";
import {
  APPROVAL_KEPT,
  hiddenUndoneWords,
  madeChange,
  madeCounts,
  notMadeSentence,
  PRESSED_EARLY,
  READING_AGAIN,
  type Reversal,
  resultWords,
  reversalOf,
  type UndoState,
  undoneWords,
  undoStateOf,
} from "./result-words";
import type { ChangePlan, ChangeRun, PlanRow, RowSource, UndoAnswer } from "./run-api";
import { forgetRun, markGone } from "./run-store";
import { didWords, durationWords, type RunStep, stepWords } from "./step-words";
import { failureKept, phaseOf, type RunningStep, useRunRead } from "./useRun";

export type RunPhase =
  | "working"
  | "review"
  | "landing"
  | "result"
  | "rejected"
  | "question"
  | "failure";

export type RunBusy = "approve" | "reject" | "undo" | "follow" | "stop";

export interface RunAction {
  readonly label: string;
  readonly run: () => void;
}

export interface RunModel {
  readonly asker: string | undefined;
  readonly busy: RunBusy | undefined;
  readonly carried: string | undefined;
  readonly changed: ReadonlySet<number>;
  readonly corrections: readonly string[];
  readonly edits: RowEdits;
  readonly ended: boolean;
  readonly endedAt?: number;
  readonly enter: () => void;
  readonly enterApproves: boolean;
  readonly failure:
    | {
        readonly action: RunAction | undefined;
        readonly bound?: boolean;
        readonly deep?: RunAction;
        readonly own: boolean;
        readonly text: string;
      }
    | undefined;
  readonly foot: string | undefined;
  readonly hint: string | undefined;
  readonly items: readonly string[];
  readonly noteAction: RunAction | undefined;
  readonly lost: string | undefined;
  readonly note: string | undefined;
  readonly phase: RunPhase;
  readonly plan: ChangePlan | undefined;
  readonly pressedEarly: boolean;
  readonly readable: boolean;
  readonly reading: boolean;
  readonly answer: string | undefined;
  readonly blocks: readonly GoingBlockData[];
  readonly reply: string | undefined;
  readonly replaced?: boolean;
  readonly retry?: RunAction;
  readonly spoken?: string;
  readonly running: readonly RunningStep[];
  readonly status: string;
  readonly steps: readonly RunStep[];
  readonly ticks: Ticks;
  readonly undo: UndoAnswer | undefined;
  readonly undoable: boolean;
  readonly waitsForChanges: boolean;
  readonly words: string;
  readonly worked: number | undefined;
  readonly writing: string | undefined;
  readonly approve: () => void;
  readonly edit: (row: number, field: string, words: string) => void;
  readonly editValue: (row: number, name: string, value: unknown) => void;
  readonly reject: () => void;
  readonly toBox: () => void;
  readonly toggle: (row: number, tick: boolean) => void;
  readonly undoRun: () => void;
  readonly values: ValueEdits;
}

const PLAN_MOVED_WORDS = "The plan changed before your approval, and nothing was approved.";

const PLAN_HIDDEN = "Something in this plan is hidden from you now, so Dispatch does not show it.";

const HIDDEN_UNDO = "Undo reverses the changes it made on the issues you can see.";

const UNDO_AGAIN = "Undo tries again each change that Dispatch can still reverse.";

const ISSUE_KEY = new RegExp(`\\b(${issueKeyPattern})\\b`, "gu");

const ISSUE_KEY_WHOLE = new RegExp(`^(?:${issueKeyPattern})$`, "u");

const LASTING_CHIP = `${CHIP} font-medium ${badgeBlocking.bg} ${badgeBlocking.text}`;

const SOURCE_CHIP = `${CHIP} ${badgeHigh.bg} ${badgeHigh.text}`;

function SourceMark({ source }: { readonly source: RowSource }): ReactNode {
  const record = ISSUE_KEY_WHOLE.test(source.record) ? (
    <IssueKey issue={source.record} tone={badgeHigh.text} />
  ) : (
    <span className="font-mono">{source.record}</span>
  );
  return (
    <div className="flex min-w-0 flex-col gap-1" data-plan-source="">
      <span className={`${SOURCE_CHIP} self-start`}>
        <span>
          from {record}
          {source.field === undefined ? null : `'s ${source.field}`}
        </span>
      </span>
      <p
        className={`border-l-2 pl-2 text-xs leading-prose ${trustWarningBorder} ${textMutedOnSurface}`}
      >
        “{source.words}”
      </p>
    </div>
  );
}

function StepLabel({ label }: { readonly label: string }): ReactNode {
  const pieces = label.split(ISSUE_KEY);
  return pieces.map((piece, at) =>
    at % 2 === 1 ? (
      // biome-ignore lint/suspicious/noArrayIndexKey: the pieces are one fixed label, in order.
      <IssueKey issue={piece} key={at} />
    ) : (
      piece
    )
  );
}

function counted<T>(
  list: readonly T[],
  wordsOf: (item: T) => string
): { readonly item: T; readonly key: string }[] {
  const seen = new Map<string, number>();
  return list.map((item) => {
    const words = wordsOf(item);
    const count = (seen.get(words) ?? 0) + 1;
    seen.set(words, count);
    return { item, key: `${count}:${words}` };
  });
}

const LEAD = "inline-flex h-9 shrink-0 items-center gap-2 md:h-7";

function ItemLink({
  issue,
  title,
}: {
  readonly issue: string;
  readonly title: string | undefined;
}): ReactNode {
  const summary = useQuery({ ...issueSummaryQuery(issue), enabled: false }).data;
  const named = summary?.title ?? title;
  return (
    <a
      className="dispatch-inline-link inline-flex max-w-full align-middle no-underline"
      data-plan-item=""
      href={buildReferencePath({ key: issue, kind: "issue" })}
    >
      <span
        className={`inline-flex max-w-full items-center gap-1.5 rounded-md border px-1.5 text-sm leading-5 whitespace-nowrap ${borderDefault} ${surfaceMutedBg}`}
        data-testid="item-chip"
      >
        <span className={`shrink-0 font-semibold ${textPrimaryOnSurface}`}>{issue}</span>
        {summary === undefined ? null : <StatusMark status={summary.status} />}
        {named === undefined ? null : (
          <span className={`min-w-0 truncate ${textSecondaryOnSurface}`}>{named}</span>
        )}
      </span>
    </a>
  );
}

const NEW_CHIP = `${CHIP} shrink-0 font-semibold ${diffAddedBg} ${diffAddedText}`;

function ParentWords({ part }: { readonly part: Part }): ReactNode {
  if (part.kind === "issue") {
    return (
      <>
        <IssueKey issue={part.key} />
        {part.title === undefined ? null : (
          <>
            {" "}
            <span className="sr-only">{part.title}</span>
          </>
        )}
      </>
    );
  }
  if (part.kind === "new") return <>{part.title} (new)</>;
  return <PartView part={part} />;
}

const BARE_FIELDS: Readonly<Record<string, true>> = { labels: true, priority: true };

function FieldWords({ change }: { readonly change: ValueChange }): ReactNode {
  return (
    <>
      {BARE_FIELDS[change.field] === true ? null : `${change.label}: `}
      <Parts parts={change.after} />
    </>
  );
}

function NewIssueFields({
  marks,
  model,
  row,
  view,
}: {
  readonly marks: ReactNode;
  readonly model: RunModel;
  readonly row: number;
  readonly view: RowView;
}): ReactNode {
  const fields = view.newIssue;
  if (fields === undefined) return null;
  const [parent] = fields.parent;
  const assignee = view.chips.find((change) => change.field === "assignee");
  const words: { readonly key: string; readonly words: ReactNode }[] = [
    { key: "project", words: fields.project },
    ...(parent === undefined
      ? []
      : [
          {
            key: "parent",
            words: (
              <>
                under <ParentWords part={parent} />
              </>
            ),
          },
        ]),
    ...view.chips
      .filter((change) => change !== assignee)
      .map((change) => ({ key: change.field, words: <FieldWords change={change} /> })),
    ...(assignee === undefined
      ? []
      : [
          {
            key: "assignee",
            words: (
              <>
                <Parts parts={assignee.after} />
                {fields.assigneeDefault ? " (default)" : null}
              </>
            ),
          },
        ]),
  ];
  return (
    <div className="flex min-w-0 flex-col gap-1" data-plan-fields="">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <span className={NEW_CHIP} data-plan-new="">
          New
        </span>
        <div className="flex min-w-0 max-w-full flex-1 flex-col">
          <Field label="Title" labelHidden>
            <Input
              aria-label={`Title of the new issue in row ${row + 1}`}
              onChange={(event) => model.edit(row, "title", event.target.value)}
              readOnly={model.busy === "approve"}
              value={fields.title}
            />
          </Field>
          <span
            aria-hidden="true"
            // biome-ignore lint/plugin: the hidden measure takes the 16 px font the page gives every input below 80rem, so the title box stays as wide as its words.
            className="invisible h-0 min-w-56 max-w-full overflow-hidden whitespace-pre border-x px-4 text-sm max-xl:text-base"
            data-plan-title-width=""
          >
            {fields.title}
          </span>
        </div>
        {marks}
      </div>
      <p className={`min-w-0 break-words text-xs ${textMutedOnSurface}`} data-plan-field-line="">
        {words.map((one, at) => (
          <span key={one.key}>
            {at === 0 ? null : <span aria-hidden="true"> · </span>}
            {one.words}
          </span>
        ))}
      </p>
    </div>
  );
}

interface Choice {
  readonly label: string;
  readonly value: string;
}

const NO_VALUE = "none";

const PRIORITY_CHOICES: readonly Choice[] = ([0, 1, 2, 3] as const).map((lane) => ({
  label: laneLabel(lane),
  value: String(lane),
}));

function PickField({
  choices,
  editor,
  onEdit,
  readOnly,
}: {
  readonly choices: readonly Choice[];
  readonly editor: Editor;
  readonly onEdit: (words: string) => void;
  readonly readOnly: boolean;
}): ReactNode {
  const id = useId();
  const items = choices.map((choice) => ({
    label: choice.label,
    value: choice.value === "" ? NO_VALUE : choice.value,
  }));
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <Label htmlFor={id}>{editor.label}</Label>
      <Select<string>
        items={items}
        onValueChange={(next) => {
          if (next !== null) onEdit(next === NO_VALUE ? "" : next);
        }}
        readOnly={readOnly}
        value={editor.value === "" ? NO_VALUE : editor.value}
      >
        <SelectTrigger id={id}>
          <SelectValue />
          <Icon name="chevron-down" />
        </SelectTrigger>
        <SelectPopup align="start" aria-label={editor.label}>
          {items.map((item) => (
            <SelectItem key={item.value} value={item.value}>
              {item.label}
            </SelectItem>
          ))}
        </SelectPopup>
      </Select>
      {editor.refusal === undefined ? null : (
        <ErrorText id={`${id}-error`}>{editor.refusal}</ErrorText>
      )}
    </div>
  );
}

function PersonField({
  editor,
  onEdit,
  readOnly,
}: {
  readonly editor: Editor;
  readonly onEdit: (words: string) => void;
  readonly readOnly: boolean;
}): ReactNode {
  const people = useQuery(usersQuery());
  const logins = (people.data ?? []).map((person) => person.login);
  const named = editor.value === "" || logins.includes(editor.value) ? [] : [editor.value];
  const choices = [
    ...(editor.clearable ? [{ label: "Unassigned", value: "" }] : []),
    ...[...named, ...logins].map((login) => ({ label: login, value: login })),
  ];
  return <PickField choices={choices} editor={editor} onEdit={onEdit} readOnly={readOnly} />;
}

const NO_LINKS: readonly [] = [];

function LabelsField({
  editor,
  onEdit,
  project,
  readOnly,
}: {
  readonly editor: Editor;
  readonly onEdit: (words: string) => void;
  readonly project: string;
  readonly readOnly: boolean;
}): ReactNode {
  const id = useId();
  return (
    <fieldset className="m-0 flex min-w-0 flex-col gap-1 border-0 p-0">
      <legend className={`mb-1 p-0 text-xs font-medium ${textSecondaryOnSurface}`}>
        {editor.label}
      </legend>
      <IssueLabels
        disabled={readOnly}
        externalLinks={NO_LINKS}
        labels={listedWords(editor.value)}
        onSave={(labels) => {
          onEdit(labels.join(", "));
          return Promise.resolve();
        }}
        project={project}
        saving={false}
        variant="rail"
      />
      {editor.refusal === undefined ? null : (
        <ErrorText id={`${id}-error`}>{editor.refusal}</ErrorText>
      )}
    </fieldset>
  );
}

const CHOICE_WORDS: Readonly<Record<string, string>> = {
  explicit: "Named components",
  inherit: "Inherited",
  none: "None",
};

function EditorField({
  editor,
  onEdit,
  project,
  readOnly,
}: {
  readonly editor: Editor;
  readonly onEdit: (words: string) => void;
  readonly project: string;
  readonly readOnly: boolean;
}): ReactNode {
  switch (editor.kind) {
    case "labels":
      return <LabelsField editor={editor} onEdit={onEdit} project={project} readOnly={readOnly} />;
    case "status":
      return (
        <PickField
          choices={editor.choices.map((status) => ({ label: statusText(status), value: status }))}
          editor={editor}
          onEdit={onEdit}
          readOnly={readOnly}
        />
      );
    case "priority":
      return (
        <PickField
          choices={[
            ...(editor.clearable ? [{ label: laneLabel(null), value: "" }] : []),
            ...PRIORITY_CHOICES,
          ]}
          editor={editor}
          onEdit={onEdit}
          readOnly={readOnly}
        />
      );
    case "assignee":
      return <PersonField editor={editor} onEdit={onEdit} readOnly={readOnly} />;
    case "choice":
      return (
        <PickField
          choices={editor.choices.map((value) => ({ label: CHOICE_WORDS[value] ?? value, value }))}
          editor={editor}
          onEdit={onEdit}
          readOnly={readOnly}
        />
      );
    case "check":
      return (
        <Checkbox
          checked={editor.value === "true"}
          label={editor.label}
          onCheckedChange={(checked) => onEdit(String(checked))}
          readOnly={readOnly}
        />
      );
    case "words":
      return (
        <Field error={editor.refusal} label={editor.label}>
          <Textarea
            onChange={(event) => onEdit(event.target.value)}
            readOnly={readOnly}
            value={editor.value}
          />
        </Field>
      );
    default:
      return (
        <Field
          description={editor.kind === "list" ? "Separate them with commas." : undefined}
          error={editor.refusal}
          label={editor.label}
        >
          <Input
            onChange={(event) => onEdit(event.target.value)}
            readOnly={readOnly}
            type={editor.kind === "date" ? "date" : "text"}
            value={editor.value}
          />
        </Field>
      );
  }
}

interface RowEditing {
  readonly editors: readonly Editor[];
  readonly open: boolean;
  readonly toggle: () => void;
}

const NO_EDITORS: readonly Editor[] = [];

function useRowEditing(model: RunModel, row: PlanRow, reviewing: boolean): RowEditing {
  const edits = model.edits[row.row];
  const editors = reviewing
    ? rowEditors(row, edits).filter(
        (editor) =>
          editor.field !== "body" && (row.class !== "create_plain" || editor.field !== "title")
      )
    : NO_EDITORS;
  const [chosen, setChosen] = useState<boolean | undefined>(undefined);
  if (!reviewing && chosen !== undefined) setChosen(undefined);
  const open = chosen ?? editors.some((editor) => edits?.[editor.field] !== undefined);
  return { editors, open, toggle: () => setChosen(!open) };
}

function EditToggle({
  editing,
  row,
}: {
  readonly editing: RowEditing;
  readonly row: number;
}): ReactNode {
  if (editing.editors.length === 0) return null;
  return (
    <Button
      aria-expanded={editing.open}
      aria-label={`Edit the values of row ${row + 1}`}
      data-plan-edit=""
      onClick={editing.toggle}
      variant="link"
    >
      Edit
    </Button>
  );
}

function RowEditors({
  editing,
  model,
  project,
  row,
}: {
  readonly editing: RowEditing;
  readonly model: RunModel;
  readonly project: string;
  readonly row: number;
}): ReactNode {
  if (!editing.open || editing.editors.length === 0) return null;
  return (
    <div className="grid w-full min-w-0 gap-2 md:grid-cols-2" data-plan-editors={row}>
      {editing.editors.map((editor) => (
        <EditorField
          editor={editor}
          key={editor.field}
          onEdit={(words) => model.edit(row, editor.field, words)}
          project={project}
          readOnly={model.busy === "approve"}
        />
      ))}
    </div>
  );
}

function BodyBlock({
  body,
  editable,
  error,
  onEdit,
  readOnly,
}: {
  readonly body: RowBody;
  readonly editable: boolean;
  readonly error?: string;
  readonly onEdit: (words: string) => void;
  readonly readOnly: boolean;
}): ReactNode {
  if (editable) {
    const lines = body.text.split("\n").length + Math.floor(body.text.length / 72);
    return (
      <Field error={error} label={body.label}>
        <Textarea
          onChange={(event) => onEdit(event.target.value)}
          readOnly={readOnly}
          rows={Math.min(8, Math.max(2, lines))}
          value={body.text}
        />
      </Field>
    );
  }
  return (
    <figure className={`flex min-w-0 flex-col gap-1 rounded-md border px-3 py-2 ${borderDefault}`}>
      <figcaption className={`text-xs ${textMutedOnSurface}`}>{body.label}</figcaption>
      <p
        className={`whitespace-pre-wrap break-words text-sm leading-prose ${textPrimaryOnSurface}`}
      >
        {body.text}
      </p>
    </figure>
  );
}

function ValueLine({ value }: { readonly value: ValueView }): ReactNode {
  if (value.before.length > 0) {
    return (
      <ChangeLine
        change={{ after: value.parts, before: value.before, field: value.name, label: value.label }}
      />
    );
  }
  return (
    <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
      <span className={textMutedOnSurfaceMuted}>{value.label}</span>
      <span className={`min-w-0 break-words ${textPrimaryOnSurface}`}>
        <Parts parts={value.parts} />
      </span>
    </span>
  );
}

function ValueChoice({
  onEdit,
  readOnly,
  value,
}: {
  readonly onEdit: (next: unknown) => void;
  readonly readOnly: boolean;
  readonly value: ValueView;
}): ReactNode {
  const id = useId();
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <Label htmlFor={id}>{value.label}</Label>
      <Select<string>
        items={value.choices.map((choice) => ({ label: choice.words, value: choice.key }))}
        onValueChange={(key) => {
          const picked = value.choices.find((choice) => choice.key === key);
          if (picked !== undefined) onEdit(picked.value);
        }}
        readOnly={readOnly}
        value={value.chosen ?? null}
      >
        <SelectTrigger id={id}>
          <SelectValue placeholder={partsText(value.parts)} />
          <Icon name="chevron-down" />
        </SelectTrigger>
        <SelectPopup align="start" aria-label={value.label}>
          {value.choices.map((choice) => (
            <SelectItem key={choice.key} value={choice.key}>
              {choice.words}
            </SelectItem>
          ))}
        </SelectPopup>
      </Select>
    </div>
  );
}

function ValueEditor({
  onEdit,
  readOnly,
  value,
}: {
  readonly onEdit: (next: unknown) => void;
  readonly readOnly: boolean;
  readonly value: ValueView;
}): ReactNode {
  switch (value.input) {
    case "check":
      return (
        <Checkbox
          checked={value.now === true}
          label={value.label}
          onCheckedChange={(checked) => onEdit(checked)}
          readOnly={readOnly}
        />
      );
    case "choice":
      return <ValueChoice onEdit={onEdit} readOnly={readOnly} value={value} />;
    case "lines":
      return (
        <Field description="One on each line." error={value.problem} label={value.label}>
          <Textarea
            onChange={(event) => onEdit(event.target.value)}
            readOnly={readOnly}
            rows={Math.min(8, Math.max(2, value.text.split("\n").length))}
            value={value.text}
          />
        </Field>
      );
    case "number":
    case "text":
      return (
        <Field error={value.problem} label={value.label}>
          <Input
            inputMode={value.input === "number" ? "decimal" : undefined}
            onChange={(event) => onEdit(event.target.value)}
            readOnly={readOnly}
            step={value.input === "number" ? "any" : undefined}
            type={value.input}
            value={value.text}
          />
        </Field>
      );
    default:
      return (
        <BodyBlock
          body={{ label: value.label, text: value.text }}
          editable={value.input === "prose"}
          error={value.problem}
          onEdit={onEdit}
          readOnly={readOnly}
        />
      );
  }
}

function CallValues({
  editable,
  onEdit,
  readOnly,
  values,
}: {
  readonly editable: boolean;
  readonly onEdit: (name: string, next: unknown) => void;
  readonly readOnly: boolean;
  readonly values: readonly ValueView[];
}): ReactNode {
  const open = (value: ValueView) => editable && value.input !== undefined;
  const lines = values.filter((value) => !value.prose && !open(value) && !value.head);
  const blocks = values.filter((value) => value.prose || open(value));
  return (
    <>
      {lines.length === 0 ? null : (
        <div className="flex min-w-0 flex-wrap gap-x-4 gap-y-1 text-xs" data-plan-values="">
          {lines.map((value) => (
            <ValueLine key={`${value.where}:${value.name}`} value={value} />
          ))}
        </div>
      )}
      {blocks.map((value) => (
        <ValueEditor
          key={`${value.where}:${value.name}`}
          onEdit={(next) => onEdit(value.name, next)}
          readOnly={readOnly}
          value={open(value) ? value : { ...value, input: undefined }}
        />
      ))}
    </>
  );
}

function DiffRow({ line }: { readonly line: DiffLine }): ReactNode {
  const words = line.text === "" ? " " : line.text;
  switch (line.kind) {
    case "added":
      return (
        <ins className={`block px-2 py-1 no-underline ${diffAddedBg} ${diffAddedText}`}>
          {words}
        </ins>
      );
    case "removed":
      return <del className={`block px-2 py-1 ${diffRemovedBg} ${diffRemovedText}`}>{words}</del>;
    case "same":
      return <span className={`block px-2 py-1 ${textMutedOnSurface}`}>{words}</span>;
  }
}

function SpecPart({
  editor,
  spec,
}: {
  readonly editor?: {
    readonly label: string;
    readonly onEdit: (words: string) => void;
    readonly readOnly: boolean;
  };
  readonly spec: string;
}): ReactNode {
  const lines = spec.split("\n").length + Math.floor(spec.length / 72);
  const lead = specLead(spec);
  return (
    <div className="flex min-w-0 flex-col gap-1">
      {lead === "" ? null : (
        <p
          className={`min-w-0 break-words text-sm leading-prose ${textSecondaryOnSurface}`}
          data-plan-spec-lead=""
        >
          {lead}
        </p>
      )}
      <details className="min-w-0 text-sm" data-plan-spec="">
        <summary className={`cursor-pointer text-xs underline ${textMutedOnSurface}`}>
          The whole spec
        </summary>
        {editor === undefined ? (
          <p
            className={`mt-1 whitespace-pre-wrap break-words leading-prose ${textSecondaryOnSurface}`}
          >
            {spec}
          </p>
        ) : (
          <div className="mt-1">
            <Field label={editor.label} labelHidden>
              <Textarea
                onChange={(event) => editor.onEdit(event.target.value)}
                readOnly={editor.readOnly}
                rows={Math.min(8, Math.max(2, lines))}
                value={spec}
              />
            </Field>
          </div>
        )}
      </details>
    </div>
  );
}

function DocumentChange({ view }: { readonly view: RowView }): ReactNode {
  const added = view.diff.filter((line) => line.kind === "added").length;
  const removed = view.diff.filter((line) => line.kind === "removed").length;
  return (
    <>
      {view.summary === undefined ? null : (
        <p className={`break-words text-sm leading-prose ${textSecondaryOnSurface}`}>
          {view.summary}
        </p>
      )}
      {view.diff.length === 0 ? null : (
        <details className="min-w-0 text-sm">
          <summary className={`cursor-pointer text-xs underline ${textMutedOnSurface}`}>
            Show the change: {removed} {removed === 1 ? "line" : "lines"} out, {added}{" "}
            {added === 1 ? "line" : "lines"} in
          </summary>
          <div
            className={`mt-1 flex min-w-0 flex-col overflow-hidden whitespace-pre-wrap break-words rounded-md border leading-prose ${borderDefault}`}
            data-plan-diff=""
          >
            {view.diff.map((line, at) => (
              // biome-ignore lint/suspicious/noArrayIndexKey: a diff is fixed text in order, and one line can come twice.
              <DiffRow key={at} line={line} />
            ))}
          </div>
        </details>
      )}
    </>
  );
}

type MarkKind =
  | "done"
  | "failed"
  | "not-done"
  | "rejected"
  | "running"
  | "skipped"
  | "undone"
  | "unknown"
  | "waiting";

type Glyph = keyof typeof MARK_PATHS | "dash" | "spinner";

const MARKS: Readonly<
  Record<MarkKind, { readonly glyph: Glyph; readonly tone: string; readonly words: string }>
> = {
  done: { glyph: "done", tone: successText, words: "Done" },
  failed: { glyph: "failed", tone: dangerText, words: "Failed" },
  "not-done": { glyph: "dash", tone: textMutedOnSurface, words: "Not done" },
  rejected: { glyph: "dash", tone: textMutedOnSurface, words: "Not made" },
  running: { glyph: "spinner", tone: textSecondaryOnSurface, words: "Making" },
  skipped: { glyph: "dash", tone: textMutedOnSurface, words: "Skipped" },
  undone: { glyph: "undone", tone: textMutedOnSurface, words: "Undone" },
  unknown: { glyph: "waiting", tone: inlineWarningText, words: "May have been made" },
  waiting: { glyph: "waiting", tone: textMutedOnSurface, words: "Waiting" },
};

function GlyphView({ glyph }: { readonly glyph: Glyph }): ReactNode {
  if (glyph === "dash") return "–";
  if (glyph === "spinner") return <Spinner />;
  return <MarkIcon kind={glyph} />;
}

const UNDO_HEADERS: Readonly<Record<UndoState, string>> = {
  all: "Plan · undone",
  none: "Plan · not undone",
  part: "Plan · undone in part",
  unread: "Plan · undo sent",
};

function markOf(
  row: PlanRow,
  model: RunModel,
  running: number | undefined,
  reversal: Reversal
): MarkKind {
  if (reversal === "undone") return "undone";
  switch (row.state) {
    case "approved":
      if (model.ended) return "not-done";
      return row.row === running ? "running" : "waiting";
    case "waiting":
      return model.replaced === true ||
        model.phase === "rejected" ||
        model.plan?.state === "rejected"
        ? "rejected"
        : "waiting";
    default:
      return row.state;
  }
}

function runningRow(rows: readonly PlanRow[], making: boolean): number | undefined {
  if (!making) return undefined;
  const done = new Set(rows.filter((row) => row.state === "done").map((row) => row.row));
  const approved = rows.filter((row) => row.state === "approved");
  const ready = approved.find((row) => (row.needs ?? []).every((need) => done.has(need)));
  return (ready ?? approved[0])?.row;
}

const KEPT_BECAUSE: Readonly<Record<string, string>> = {
  "cannot restore another person's claim": "another person holds the claim now",
  "kept; the field is no longer the run's change": "it changed after this run",
};

function subjectOf(field: UndoField): string {
  const label = fieldLabel(field.field);
  return `${label.charAt(0).toUpperCase()}${label.slice(1)}`;
}

function keptWords(field: UndoField): string {
  const because = KEPT_BECAUSE[field.message] ?? field.message.replace(/[.!?]$/u, "");
  const by = field.by === undefined ? "" : `, by ${field.by.id}`;
  return `${subjectOf(field)} stays: ${because}${by}.`;
}

function undoFields(
  undo: UndoAnswer | undefined,
  plan: ChangePlan,
  row: number
): readonly UndoField[] {
  return (undo?.lines ?? [])
    .filter((line) => line.plan === plan.plan && line.row === row)
    .flatMap((line) => line.fields ?? []);
}

function RowMark({ kind }: { readonly kind: MarkKind }): ReactNode {
  const mark = MARKS[kind];
  return (
    <span className={`inline-flex size-4 shrink-0 items-center justify-center ${mark.tone}`}>
      <span aria-hidden="true" className="inline-flex">
        <GlyphView glyph={mark.glyph} />
      </span>
      <span className="sr-only">{mark.words}</span>
    </span>
  );
}

function PlanRowItem({
  model,
  plan,
  row,
  running,
}: {
  readonly model: RunModel;
  readonly plan: ChangePlan;
  readonly row: PlanRow;
  readonly running: number | undefined;
}): ReactNode {
  const view = rowView(row, plan, model.edits, model.values);
  const reviewing = model.phase === "review" && model.replaced !== true && inReview(row);
  const reversal = reversalOf(row, plan, model.undo);
  const kind = markOf(row, model, running, reversal);
  const failed = row.state === "failed";
  const quiet = kind === "undone" || kind === "rejected" || kind === "skipped";
  const danger = !quiet && !failed && endsSomething(row, view);
  const fields = undoFields(model.undo, plan, row.row);
  const notUndone = fields.filter((field) => !field.ok).map(keptWords);
  const undoneInPart =
    reversal === "part"
      ? fields.filter((field) => field.ok).map((field) => `${subjectOf(field)} undone.`)
      : [];
  const warned = view.kept && row.state === "waiting";
  const waitsWhy =
    row.state === "waiting" && row.review?.outcome === "waits"
      ? reviewWaitWords(row.review)
      : undefined;
  const editing = useRowEditing(model, row, reviewing);
  const chips = reviewing
    ? view.chips
    : view.chips.filter(
        (change) => change.field !== "assignee" || partsText(change.after) !== model.asker
      );
  const newIssue = reviewing && view.newIssue !== undefined;
  const itemKey =
    row.class === "field" &&
    view.changes.length > 0 &&
    row.issue !== undefined &&
    ISSUE_KEY_WHOLE.test(row.issue)
      ? row.issue
      : undefined;
  const marks = (
    <>
      {reviewing && view.needs.some((need) => !isTicked(model.ticks, need)) ? (
        <span className={`ml-2 ${QUIET_CHIP}`} data-plan-needs="">
          Needs the change above
        </span>
      ) : null}
      {reviewing && rowEdited(row, model.edits, model.values) ? (
        <span className={`ml-2 ${QUIET_CHIP}`} data-plan-edited="">
          Edited
        </span>
      ) : null}
      {model.changed.has(row.row) ? (
        <span className={`ml-2 ${CHIP} font-medium ${surfaceMutedBg} ${inlineWarningText}`}>
          {changedWords(view)}
        </span>
      ) : null}
      {row.outcome_unknown === true && row.state === "waiting" ? (
        <span className={`ml-2 ${CHIP} font-medium ${surfaceMutedBg} ${inlineWarningText}`}>
          {MARKS.unknown.words}
        </span>
      ) : null}
      {row.review?.outcome === "passed" && row.state === "done" ? (
        <span className={`ml-2 ${QUIET_CHIP}`} data-plan-review="passed">
          Ran · passed review
        </span>
      ) : null}
      {reversal === undefined && view.kept && row.state === "done" ? (
        <span className={`ml-2 ${CHIP} font-medium ${surfaceMutedBg} ${inlineWarningText}`}>
          Sent, not undone
        </span>
      ) : null}
      {reversal === "undone" ? <span className={`ml-2 ${QUIET_CHIP}`}>Undone</span> : null}
      {reversal === "kept" ? (
        <span className={`ml-2 ${CHIP} font-medium ${surfaceMutedBg} ${inlineWarningText}`}>
          {row.class === "send" ? "Sent, not undone" : "Not undone"}
        </span>
      ) : null}
      {reversal === "part" ? (
        <span className={`ml-2 ${CHIP} font-medium ${surfaceMutedBg} ${inlineWarningText}`}>
          Undone in part
        </span>
      ) : null}
      {reviewing
        ? null
        : chips.map((change) => (
            <span className="ml-2" key={`${change.field}:${partsText(change.after)}`}>
              <Chip change={change} />
            </span>
          ))}
      {view.changes.length === 0 && editing.editors.length > 0 ? (
        <>
          {" "}
          <EditToggle editing={editing} row={row.row} />
        </>
      ) : null}
    </>
  );
  return (
    <li
      className={`flex min-w-0 items-start gap-2 border-b px-3 py-2 text-sm last:border-b-0 any-pointer-coarse:pt-1 any-pointer-coarse:pb-3 ${borderDefault}`}
      data-plan-danger={danger ? "" : undefined}
      data-plan-mark={kind}
      data-plan-row={row.row}
    >
      <span className={LEAD}>
        {reviewing ? (
          <Checkbox
            aria-label={partsText(view.sentence)}
            checked={isTicked(model.ticks, row.row)}
            data-plan-tick={row.row}
            label={`${row.row + 1}.`}
            onCheckedChange={(checked) => model.toggle(row.row, checked)}
            readOnly={model.busy === "approve"}
          />
        ) : (
          <>
            <RowMark kind={kind} />
            <span className={textMutedOnSurfaceMuted}>{row.row + 1}.</span>
          </>
        )}
      </span>
      <div className="flex min-w-0 flex-1 flex-col gap-2 pt-2 md:pt-1">
        <div className="flex min-w-0 flex-col gap-1">
          {newIssue ? (
            <NewIssueFields marks={marks} model={model} row={row.row} view={view} />
          ) : (
            <p
              className={`min-w-0 break-words ${
                quiet ? textMutedOnSurface : danger ? dangerText : textPrimaryOnSurface
              }`}
            >
              {itemKey === undefined ? (
                <Parts parts={view.sentence} />
              ) : (
                <ItemLink issue={itemKey} title={plan.titles?.[itemKey]} />
              )}
              {marks}
            </p>
          )}
          {view.changes.length === 0 ? null : (
            <div
              className={`flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 text-xs ${danger ? dangerText : ""}`}
            >
              {view.changes.map((change) => (
                <ChangeLine change={change} key={change.field} />
              ))}
              <EditToggle editing={editing} row={row.row} />
            </div>
          )}
          {view.also === undefined ? null : (
            <p className={`min-w-0 break-words text-xs ${textMutedOnSurface}`} data-plan-also="">
              {view.also}
            </p>
          )}
          {waitsWhy === undefined ? null : (
            <p
              className={`min-w-0 break-words text-xs ${inlineWarningText}`}
              data-plan-review="waits"
            >
              Waits for you: {waitsWhy}
            </p>
          )}
        </div>
        {newIssue || !reviewing || (chips.length === 0 && !warned) ? null : (
          <span className="flex min-w-0 flex-wrap items-center gap-1" data-plan-chips="">
            {warned ? <span className={LASTING_CHIP}>Cannot be undone</span> : null}
            {chips.map((change) => (
              <Chip change={change} key={`${change.field}:${partsText(change.after)}`} />
            ))}
          </span>
        )}
        {view.spec === undefined ? null : (
          <SpecPart
            editor={
              reviewing && view.newIssue !== undefined && row.editable?.includes("spec") === true
                ? {
                    label: `Spec of the new issue in row ${row.row + 1}`,
                    onEdit: (words) => model.edit(row.row, "spec", words),
                    readOnly: model.busy === "approve",
                  }
                : undefined
            }
            spec={view.spec}
          />
        )}
        {row.source === undefined ? null : <SourceMark source={row.source} />}
        <RowEditors editing={editing} model={model} project={rowProject(row)} row={row.row} />
        {view.quote === undefined ? null : (
          <p
            className={`border-l-2 pl-2 text-xs leading-prose ${borderDefault} ${textMutedOnSurface}`}
          >
            Asked: “{view.quote}”
          </p>
        )}
        {view.body === undefined ? null : (
          <BodyBlock
            body={view.body}
            editable={reviewing}
            onEdit={(words) => model.edit(row.row, "body", words)}
            readOnly={model.busy === "approve"}
          />
        )}
        {view.values.length === 0 ? null : (
          <CallValues
            editable={reviewing}
            onEdit={(name, next) => model.editValue(row.row, name, next)}
            readOnly={model.busy === "approve"}
            values={view.values}
          />
        )}
        {view.summary === undefined && view.diff.length === 0 ? null : (
          <DocumentChange view={view} />
        )}
        {kind === "running" ? (
          <p className={`text-xs ${textMutedOnSurface}`}>Making the change…</p>
        ) : null}
        {row.reason === undefined || row.state === "waiting" ? null : (
          <p className={`text-xs ${failed ? dangerText : textMutedOnSurfaceMuted}`}>{row.reason}</p>
        )}
        {failed && row.retry !== true && model.replaced !== true ? (
          <span>
            <Button data-plan-instead="" onClick={model.toBox} variant="link">
              Say what to do instead
            </Button>
          </span>
        ) : null}
        {undoneInPart.map((message) => (
          <p className={`text-xs ${textMutedOnSurface}`} key={message}>
            {message}
          </p>
        ))}
        {notUndone.map((message) => (
          <p className={`text-xs ${inlineWarningText}`} key={message}>
            {message}
          </p>
        ))}
      </div>
    </li>
  );
}

function undoSentence(rows: readonly PlanRow[]): string {
  const made = rows.filter(madeChange);
  const undoes = made.filter((row) => !cannotUndo(row)).length;
  const what = `${made.length === 1 ? "change that was" : "changes that were"} made, newest first.`;
  return undoes === made.length
    ? `Undo reverses the ${made.length} ${what}`
    : `Undo reverses ${undoes} of the ${made.length} ${what}`;
}

const FOOT_ROOM_PX = 24;

function useFootRoom(foot: RefObject<HTMLDivElement | null>, now: boolean): void {
  useLayoutEffect(() => {
    const node = foot.current;
    const view = now ? node?.closest<HTMLElement>("[data-plan-scroll]") : null;
    if (node === null || view === null || view === undefined) return;
    const fit = () => {
      view.style.scrollPaddingBottom = `${Math.ceil(node.getBoundingClientRect().height) + FOOT_ROOM_PX}px`;
    };
    fit();
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(fit);
    sizes?.observe(node);
    return () => {
      sizes?.disconnect();
      view.style.scrollPaddingBottom = "";
    };
  }, [foot, now]);
}

function PlanFoot({
  model,
  now,
  plan,
  rows,
}: {
  readonly model: RunModel;
  readonly now: boolean;
  readonly plan: ChangePlan;
  readonly rows: readonly PlanRow[];
}): ReactNode {
  const foot = useRef<HTMLDivElement>(null);
  useFootRoom(foot, now);
  const earlyId = useId();
  const busy = model.busy !== undefined;
  const notMade = notMadeSentence(rows, plan);
  const words = approveWords(rows, model.ticks);
  const sent = rows.some((row) => row.class === "send" && row.state === "done");
  let body: ReactNode;
  switch (model.phase) {
    case "review": {
      const early = model.pressedEarly;
      const refused =
        busy && model.busy !== "approve"
          ? "Dispatch is answering."
          : (approveHeld(rows, model.ticks, model.edits, model.values) ??
            (model.readable
              ? undefined
              : model.reading
                ? READING_AGAIN
                : early
                  ? { id: earlyId, words: PRESSED_EARLY }
                  : "Read the plan first."));
      body = (
        <>
          <Button
            data-plan-approve=""
            enterKey={model.enterApproves}
            onClick={model.approve}
            onClickCapture={refused === undefined ? undefined : model.approve}
            pending={busy && model.busy === "approve"}
            refused={refused}
            variant="primary"
          >
            {words}
          </Button>
          <Button
            data-plan-reject=""
            onClick={model.reject}
            pending={model.busy === "reject"}
            refused={busy && model.busy !== "reject" ? "Dispatch is answering." : undefined}
            variant="secondary"
          >
            Discard
          </Button>
          <span
            aria-live="polite"
            className={`min-w-0 text-xs ${inlineWarningText}`}
            data-plan-early=""
            id={earlyId}
          >
            {early ? PRESSED_EARLY : null}
          </span>
        </>
      );
      break;
    }
    case "landing":
      body = model.waitsForChanges ? (
        <span className={textSecondaryOnSurface}>{APPROVAL_KEPT}</span>
      ) : (
        <span className={`inline-flex h-9 items-center gap-2 md:h-7 ${textSecondaryOnSurface}`}>
          <Spinner />
          Making the changes…
        </span>
      );
      break;
    case "rejected":
      body = <span className={textSecondaryOnSurface}>Discarded. Nothing changed.</span>;
      break;
    default: {
      const { undo } = model;
      const result = resultWords(plan);
      const saidAbove =
        undo === undefined &&
        plan.state !== "rejected" &&
        model.failure?.text.includes(result) === true;
      body = (
        <>
          <span className="flex min-w-0 flex-1 flex-col gap-1">
            {saidAbove ? null : (
              <span className={textPrimaryOnSurface}>
                {undo !== undefined
                  ? undoneWords(rows, plan, undo)
                  : plan.state === "rejected"
                    ? `${result}. You discarded the rest.`
                    : result}
              </span>
            )}
            {notMade === undefined || undo !== undefined ? null : (
              <span className={`text-xs ${dangerText}`} data-plan-not-made="">
                {notMade}
              </span>
            )}
            {model.undoable ? (
              <span className={`text-xs ${textMutedOnSurface}`}>
                {undo !== undefined
                  ? UNDO_AGAIN
                  : `${undoSentence(rows)}${sent ? " Undo leaves a sent message sent." : ""}`}
              </span>
            ) : null}
          </span>
          {model.undoable ? (
            <Button onClick={model.undoRun} pending={model.busy === "undo"} variant="secondary">
              Undo
            </Button>
          ) : null}
        </>
      );
    }
  }
  return (
    <div
      className={`sticky -bottom-3 flex min-h-12 flex-wrap items-center gap-x-3 gap-y-2 rounded-b-md border-t px-3 py-2 text-sm ${borderDefault} ${surfaceBg}`}
      data-plan-foot=""
      ref={foot}
    >
      {body}
    </div>
  );
}

function sameWords(one: string, other: string): boolean {
  const plain = (words: string) =>
    words
      .replace(/[.!?]+$/u, "")
      .trim()
      .toLowerCase();
  return plain(one) === plain(other);
}

function approvalsTrigger(from: HTMLElement | null): HTMLElement | null {
  for (let node = from?.parentElement ?? null; node !== null; node = node.parentElement) {
    const found = node.querySelector<HTMLElement>("[data-run-mode] button");
    if (found !== null) return found;
  }
  return null;
}

function ApprovalLink({ mode }: { readonly mode: ApprovalMode }): ReactNode {
  const place = useRef<HTMLSpanElement>(null);
  const [reachable, setReachable] = useState(false);
  useLayoutEffect(() => {
    const found = approvalsTrigger(place.current) !== null;
    setReachable((was) => (was === found ? was : found));
  });
  const words = `Approval: ${MODE_LABELS[mode]}`;
  return (
    <span className={`shrink-0 text-xs ${textMutedOnSurfaceMuted}`} data-plan-mode="" ref={place}>
      {reachable ? (
        <button
          className="cursor-pointer hover:underline"
          onClick={() => approvalsTrigger(place.current)?.click()}
          type="button"
        >
          {words}
          <span aria-hidden="true"> ›</span>
        </button>
      ) : (
        words
      )}
    </span>
  );
}

function appliedWords(made: number, asked: number): string {
  if (made === 0) return "No changes applied";
  const noun = asked === 1 ? "change" : "changes";
  return made === asked ? `Applied ${made} ${noun}` : `Applied ${made} of ${asked} ${noun}`;
}

const EDITOR_CONTROLS =
  "[data-plan-editors] :is(input, textarea, select, button, [tabindex='0']):not([aria-disabled='true'])";

function plainLetter(event: KeyboardEvent<HTMLElement>): boolean {
  return (
    !event.altKey &&
    !event.ctrlKey &&
    !event.metaKey &&
    !event.shiftKey &&
    event.key.length === 1 &&
    /\p{L}/u.test(event.key)
  );
}

function inPicker(target: EventTarget): boolean {
  return (
    target instanceof HTMLElement &&
    target.closest('[aria-autocomplete], [role="listbox"]') !== null
  );
}

export function PlanList({
  model,
  now = false,
  plan,
}: {
  readonly model: RunModel;
  readonly now?: boolean;
  readonly plan: ChangePlan;
}): ReactNode {
  const [opened, setOpened] = useState(false);
  const rows = plan.rows ?? [];
  const running = runningRow(rows, model.phase === "landing" && !model.waitsForChanges);
  const onKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (inputMethodKey(event) || inPicker(event.target)) return;
    const ticks = [
      ...event.currentTarget.querySelectorAll<HTMLElement>(`[${PLAN_TICK_ATTRIBUTE}]`),
    ];
    const at = event.target instanceof HTMLElement ? ticks.indexOf(event.target) : -1;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      model.toBox();
    } else if ((event.key === "ArrowDown" || event.key === "ArrowUp") && at !== -1) {
      event.preventDefault();
      const next = ticks[(at + (event.key === "ArrowDown" ? 1 : -1) + ticks.length) % ticks.length];
      next?.focus();
    } else if (at !== -1 && plainLetter(event)) {
      const line = ticks[at]?.closest<HTMLElement>("[data-plan-row]");
      const edit = line?.querySelector<HTMLElement>("[data-plan-edit]");
      if (event.key.toLowerCase() !== "e" || line == null || edit == null) {
        model.toBox();
        return;
      }
      event.preventDefault();
      if (event.repeat) return;
      if (edit.getAttribute("aria-expanded") !== "true") flushSync(() => edit.click());
      line.querySelector<HTMLElement>(EDITOR_CONTROLS)?.focus();
    } else if (
      event.key === "Enter" &&
      (at !== -1 ||
        event.target instanceof HTMLInputElement ||
        (event.target instanceof HTMLElement && event.target.hasAttribute("data-plan-approve")))
    ) {
      event.preventDefault();
      const plain = !event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey;
      if (!plain || event.repeat) return;
      if (event.target instanceof HTMLInputElement) model.toBox();
      else model.enter();
    }
  };
  const { asked, made } = madeCounts(rows);
  const replaced = model.replaced === true;
  const reviewing = model.phase === "review" || replaced;
  const title = planTitle(rows);
  const summary = plan.summary.trim();
  const summaryShown = reviewing && summary !== "" && !sameWords(summary, title);
  const discarded = model.phase === "rejected" || plan.state === "rejected";
  const applying = model.phase === "landing" && !model.waitsForChanges;
  const applied =
    model.undo === undefined &&
    (plan.state === "done" || plan.state === "approved") &&
    model.phase !== "landing" &&
    !reviewing;
  const header =
    model.undo !== undefined
      ? UNDO_HEADERS[undoStateOf(rows, plan, model.undo)]
      : discarded
        ? "Plan · discarded"
        : applying
          ? `Applying ${Math.min(made + 1, asked)} of ${asked}…`
          : model.phase === "landing"
            ? "Plan · approved · waiting"
            : applied
              ? [
                  appliedWords(made, asked),
                  model.endedAt === undefined ? undefined : clockWords(model.endedAt),
                ]
                  .filter((part) => part !== undefined)
                  .join(" · ")
              : "Plan";
  if (applied && !now && !opened) {
    return (
      <section
        aria-label="Plan"
        className={`flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 rounded-md border px-3 py-1 text-sm ${borderDefault}`}
        data-plan-folded=""
      >
        <DisclosureButton onClick={() => setOpened(true)} open={false}>
          {appliedWords(made, asked)}
        </DisclosureButton>
        {model.undoable ? (
          <Button onClick={model.undoRun} pending={model.busy === "undo"} variant="secondary">
            Undo
          </Button>
        ) : null}
      </section>
    );
  }
  return (
    <section
      aria-label={replaced ? undefined : "Plan"}
      className={`rounded-md border ${borderDefault}`}
      data-plan-now={now ? `${plan.plan}:${plan.version}` : undefined}
      onKeyDown={onKeyDown}
    >
      {reviewing ? (
        <header className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-4 gap-y-1 px-3 pt-3 pb-2">
          <span
            className={`min-w-0 text-sm font-semibold ${textPrimaryOnSurface}`}
            data-plan-title=""
          >
            {title}
          </span>
          {replaced ? null : <ApprovalLink mode={plan.mode} />}
        </header>
      ) : (
        <header
          className={`flex min-w-0 flex-wrap items-center justify-between gap-x-4 gap-y-1 rounded-t-md border-b px-3 py-2 text-xs ${borderDefault} ${surfaceMutedBg}`}
        >
          <span className={`font-semibold ${textSecondaryOnSurface}`} data-plan-header="">
            {header}
          </span>
          {applying || applied ? null : (
            <span className={textMutedOnSurfaceMuted}>{planCount(rows)}</span>
          )}
        </header>
      )}
      {summaryShown ? (
        <p
          className={`min-w-0 break-words px-3 pb-2 text-sm ${textSecondaryOnSurface}`}
          data-plan-summary=""
        >
          {summary}
        </p>
      ) : null}
      <ol className="min-w-0">
        {rows.map((row) => (
          <PlanRowItem key={row.row} model={model} plan={plan} row={row} running={running} />
        ))}
      </ol>
      {replaced ? null : <PlanFoot model={model} now={now} plan={plan} rows={rows} />}
    </section>
  );
}

function StepItem({ step }: { readonly step: RunStep }): ReactNode {
  const failed = step.failed !== undefined;
  return (
    <li className="flex min-w-0 items-start gap-2" data-plan-step-failed={failed ? "" : undefined}>
      {step.kind === "left" ? (
        <span
          aria-hidden="true"
          className={`inline-flex h-5 w-4 shrink-0 items-center justify-center ${textMutedOnSurface}`}
        >
          –
        </span>
      ) : (
        <span
          className={`inline-flex h-5 w-4 shrink-0 items-center justify-center ${failed ? dangerText : successText}`}
        >
          <MarkIcon kind={failed ? "failed" : "done"} />
        </span>
      )}
      <span className="min-w-0 break-words">
        <StepLabel label={stepWords(step)} />
      </span>
    </li>
  );
}

function StepList({ steps }: { readonly steps: readonly RunStep[] }): ReactNode {
  return (
    <ul className="flex flex-col gap-1" data-plan-done-steps="">
      {counted(steps, (step) => step.label).map(({ item, key }) => (
        <StepItem key={key} step={item} />
      ))}
    </ul>
  );
}

const SECOND_MS = 1_000;

const STEPS_SHOWN = 3;

function useClock(ticking: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!ticking) return;
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), SECOND_MS);
    return () => clearInterval(timer);
  }, [ticking]);
  return now;
}

function LiveLine({
  children,
  timer,
  working = false,
}: {
  readonly children: ReactNode;
  readonly timer: string | undefined;
  readonly working?: boolean;
}): ReactNode {
  const className = `flex min-w-0 items-start gap-2 ${textMutedOnSurface}`;
  const body = (
    <>
      <span className="inline-flex h-5 w-4 shrink-0 items-center justify-center">
        <Spinner />
      </span>
      <span className="min-w-0 break-words">
        {children}…{timer === undefined ? null : ` ${timer}`}
      </span>
    </>
  );
  return working ? (
    <p className={className} data-plan-working="">
      {body}
    </p>
  ) : (
    <li className={className} data-plan-step-running="">
      {body}
    </li>
  );
}

function WorkingSteps({ model }: { readonly model: RunModel }): ReactNode {
  const [since] = useState(() => Date.now());
  const [open, setOpen] = useState(false);
  const now = useClock(true);
  const timer = durationWords(Math.max(0, Math.floor((now - since) / SECOND_MS)));
  const { running } = model;
  const finished = model.steps.filter((step) => step.kind !== "left");
  const left = model.steps.filter((step) => step.kind === "left");
  const older = finished.slice(0, Math.max(0, finished.length - STEPS_SHOWN));
  const shown = open ? finished : finished.slice(older.length);
  const live = running.slice(0, STEPS_SHOWN);
  const more = running.length - live.length;
  const folded = didWords(older).join(" · ");
  return (
    <div
      className={`flex min-w-0 flex-col gap-1 text-sm ${textSecondaryOnSurface}`}
      data-plan-steps=""
    >
      {older.length === 0 ? null : (
        <DisclosureButton onClick={() => setOpen(!open)} open={open}>
          {`${folded.charAt(0).toUpperCase()}${folded.slice(1)}`}
        </DisclosureButton>
      )}
      {shown.length === 0 ? null : <StepList steps={shown} />}
      {left.length === 0 ? null : <StepList steps={left} />}
      {running.length === 0 ? (
        <LiveLine timer={timer} working>
          Thinking
        </LiveLine>
      ) : (
        <ul className="flex flex-col gap-1">
          {live.map((step, at) => (
            <LiveLine
              key={`${step.pair ?? step.label}-${step.since}`}
              timer={more === 0 && at === live.length - 1 ? timer : undefined}
            >
              <StepLabel label={step.label} />
            </LiveLine>
          ))}
          {more === 0 ? null : <LiveLine timer={timer}>and {more} more</LiveLine>}
        </ul>
      )}
    </div>
  );
}

function answerStarted(model: RunModel): boolean {
  return model.writing !== undefined || model.reply !== undefined || model.answer !== undefined;
}

function Steps({ model }: { readonly model: RunModel }): ReactNode {
  const [open, setOpen] = useState(false);
  if (model.phase === "working" && !answerStarted(model)) return <WorkingSteps model={model} />;
  const done = model.steps.filter((step) => step.kind !== "left");
  const left = model.steps.filter((step) => step.kind === "left");
  const did = didWords(done, model.plan !== undefined).join(", ");
  const summary = [
    model.worked === undefined || model.worked <= 0
      ? undefined
      : `Worked for ${durationWords(Math.max(1, Math.round(model.worked / SECOND_MS)))}`,
    did === "" ? undefined : did,
  ].filter((part) => part !== undefined);
  return (
    <>
      {done.length === 0 ? (
        summary.length === 0 ? null : (
          <p className={`text-xs ${textMutedOnSurface}`}>{summary.join(" · ")}</p>
        )
      ) : (
        <div className={`min-w-0 text-sm ${textSecondaryOnSurface}`} data-plan-steps="">
          <DisclosureButton onClick={() => setOpen(!open)} open={open}>
            {summary.join(" · ")}
          </DisclosureButton>
          {open ? <StepList steps={done} /> : null}
        </div>
      )}
      {left.length === 0 ? null : (
        <div className={`text-sm ${textSecondaryOnSurface}`}>
          <StepList steps={left} />
        </div>
      )}
    </>
  );
}

function RequestHeading({
  corrections,
  now = false,
  words,
}: {
  readonly corrections: readonly string[];
  readonly now?: boolean;
  readonly words: string;
}): ReactNode {
  const [whole, setWhole] = useState(false);
  const [cut, setCut] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => {
    const node = heading.current;
    if (node === null || words === "") return;
    const measure = () => setCut(node.scrollHeight > node.clientHeight + 1);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const watch = new ResizeObserver(measure);
    watch.observe(node);
    return () => watch.disconnect();
  }, [words]);
  return (
    <div
      className={`flex w-fit max-w-full shrink-0 flex-col gap-1 self-start rounded-lg px-3 py-2 ${surfaceMutedBg}`}
      data-plan-turn={now ? "" : undefined}
    >
      <p className="sr-only">You</p>
      <div className="relative">
        <h2
          className={`whitespace-pre-line break-words text-sm ${whole ? "" : "line-clamp-4"} ${textPrimaryOnSurface}`}
          ref={heading}
        >
          {words}
        </h2>
        {cut || whole ? (
          // biome-ignore lint/plugin/native-control: a tap anywhere on the request's words opens or closes it; the button lies over the words and draws nothing.
          <button
            aria-expanded={whole}
            className="absolute inset-0 cursor-pointer"
            data-plan-request=""
            onClick={() => setWhole(!whole)}
            type="button"
          >
            <span className="sr-only">
              {whole ? "Show less of the request" : "Show the whole request"}
            </span>
          </button>
        ) : null}
      </div>
      {corrections.length === 0 ? null : (
        <ol className="flex min-w-0 flex-col gap-1" data-plan-corrections="">
          {counted(corrections, (words) => words).map(({ item, key }) => (
            <li
              className={`whitespace-pre-line break-words text-sm ${textSecondaryOnSurface}`}
              key={key}
            >
              {item}
            </li>
          ))}
        </ol>
      )}
    </div>
  );
}

const COPIED_MS = 2000;

function AnswerActions({ model }: { readonly model: RunModel }): ReactNode {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), COPIED_MS);
    return () => clearTimeout(timer);
  }, [copied]);
  const text = model.answer ?? model.reply;
  if (text === undefined && model.retry === undefined) return null;
  return (
    <span
      className="inline-flex items-center gap-3 opacity-0 transition-opacity group-hover/turn:opacity-100 focus-within:opacity-100 any-pointer-coarse:opacity-100"
      data-run-foot-actions=""
    >
      {text === undefined ? null : (
        <Button
          aria-label={copied ? "Copied the answer" : "Copy the answer"}
          onClick={() => void copyText(text).then(setCopied)}
          variant="link"
        >
          {copied ? "Copied" : "Copy"}
        </Button>
      )}
      {model.retry === undefined ? null : (
        <Button onClick={model.retry.run} variant="link">
          {model.retry.label}
        </Button>
      )}
    </span>
  );
}

function RunFoot({ model }: { readonly model: RunModel }): ReactNode {
  return model.foot === undefined ? null : (
    <div className={`flex min-w-0 flex-wrap items-center gap-x-3 text-xs ${textMutedOnSurface}`}>
      <p data-run-foot="">{model.foot}</p>
      <AnswerActions model={model} />
    </div>
  );
}

function RunBlocks({ model }: { readonly model: RunModel }): ReactNode {
  return <AnswerBlocks asOf={model.endedAt} blocks={model.blocks} />;
}

function SpokenStatus({ model }: { readonly model: RunModel }): ReactNode {
  if (model.phase !== "question") return model.status;
  return (
    <PlainText markdown={model.status} taskComments={WHOLE_TEXT}>
      {(text) => text ?? ""}
    </PlainText>
  );
}

function HiddenPlan({ model }: { readonly model: RunModel }): ReactNode {
  const { undo } = model;
  const kept = (undo?.lines ?? []).flatMap((line) =>
    (line.fields ?? []).filter((field) => !field.ok).map(keptWords)
  );
  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 rounded-md border px-3 py-2 text-sm ${borderDefault}`}
      data-plan-hidden=""
    >
      <span className="flex min-w-0 flex-1 flex-col gap-1">
        {undo === undefined ? null : (
          <span className={textPrimaryOnSurface}>{hiddenUndoneWords(undo)}</span>
        )}
        {kept.map((words) => (
          <span className={`text-xs ${inlineWarningText}`} key={words}>
            {words}
          </span>
        ))}
        <span className={textSecondaryOnSurface}>
          {model.undoable ? `${PLAN_HIDDEN} ${HIDDEN_UNDO}` : PLAN_HIDDEN}
        </span>
      </span>
      {model.undoable ? (
        <Button onClick={model.undoRun} pending={model.busy === "undo"} variant="secondary">
          Undo
        </Button>
      ) : null}
    </div>
  );
}

function hiddenShown(model: RunModel): boolean {
  return (
    model.plan === undefined &&
    model.phase === "result" &&
    (model.undoable || model.undo !== undefined)
  );
}

export function TurnView({
  model,
  turn,
}: {
  readonly model: RunModel;
  readonly turn: string;
}): ReactNode {
  const said = saidNow(model);
  const replaced = model.replaced === true;
  return (
    <div
      className={`group/turn flex min-w-0 flex-col gap-3 ${replaced ? "opacity-60" : ""}`}
      data-plan-earlier={turn}
      data-plan-replaced={replaced ? "" : undefined}
      tabIndex={-1}
    >
      <RequestHeading corrections={model.corrections} words={model.words} />
      {replaced ? <p className={`self-start ${QUIET_CHIP}`}>Replaced</p> : null}
      <Steps model={model} />
      <RunBlocks model={model} />
      {model.answer === undefined ? null : <RunWords model={model} words={model.answer} />}
      {said === undefined ? null : <RunWords model={model} words={said} />}
      {model.plan === undefined ? null : <PlanList model={model} plan={model.plan} />}
      {hiddenShown(model) ? <HiddenPlan model={model} /> : null}
      {replaced ? null : <RunFoot model={model} />}
      {replaced || model.note === undefined ? null : (
        <p className={`min-w-0 text-sm ${dangerText}`}>{model.note}</p>
      )}
      <p aria-live="polite" className="sr-only" role="status">
        {model.spoken ?? ""}
      </p>
    </div>
  );
}

function markScrollSides(pre: HTMLElement): void {
  const left = pre.scrollLeft > 1;
  const right = pre.scrollLeft + pre.clientWidth < pre.scrollWidth - 1;
  const more = [left ? "left" : "", right ? "right" : ""].filter(Boolean).join(" ");
  if (more === "") pre.removeAttribute("data-more");
  else if (pre.dataset.more !== more) pre.dataset.more = more;
}

function markAllScrollSides(root: HTMLElement): void {
  for (const pre of root.querySelectorAll<HTMLElement>("pre")) markScrollSides(pre);
}

function useScrollSides(shown: RefObject<HTMLElement | null>, words: string): void {
  useLayoutEffect(() => {
    const root = shown.current;
    if (root === null) return;
    const onScroll = (event: Event) => {
      if (event.target instanceof HTMLElement && event.target.tagName === "PRE") {
        markScrollSides(event.target);
      }
    };
    root.addEventListener("scroll", onScroll, true);
    const sizes =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(() => markAllScrollSides(root));
    sizes?.observe(root);
    return () => {
      root.removeEventListener("scroll", onScroll, true);
      sizes?.disconnect();
    };
  }, [shown]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the words are the trigger: each new piece of the answer may draw or widen a code block, and the marks read the drawn blocks, not the words.
  useLayoutEffect(() => {
    if (shown.current !== null) markAllScrollSides(shown.current);
  }, [shown, words]);
}

function RunWords({
  model,
  words,
}: {
  readonly model: RunModel;
  readonly words: string;
}): ReactNode {
  const shown = useRef<HTMLDivElement>(null);
  useScrollSides(shown, words);
  return (
    <div className="flex min-w-0 items-start gap-2" data-plan-answer="">
      <span className="inline-flex h-5 shrink-0 items-center">
        <Sparkle />
      </span>
      <div
        className={`min-w-0 flex-1 break-words text-sm leading-prose [&_:is(th,td)>p]:min-w-[max(1em,min(var(--proof-cell-line,0px),6em))]! ${textPrimaryOnSurface}`}
        data-plan-words=""
        ref={shown}
      >
        <MarkdownBody
          chips
          knownIssueKeys={model.items}
          markdown={words}
          referenceText={model.items.join(" ")}
          softBreaks="line"
          surface="agent-turn-text"
          taskComments={WHOLE_TEXT}
        />
      </div>
    </div>
  );
}

function saidNow({ phase, reply, writing }: RunModel): string | undefined {
  switch (phase) {
    case "question":
      return reply;
    case "working":
      return reply ?? writing;
    case "failure":
      return reply === undefined ? writing : undefined;
    default:
      return undefined;
  }
}

function changedWords(view: RowView): string {
  const now = view.changes
    .map((change) => partsText(change.before))
    .filter((words) => words !== "");
  return now.length === 0
    ? "Changed since the plan"
    : `Changed since the plan: now ${now.join(", ")}`;
}

function RunEnd({
  failure,
  steps,
}: {
  readonly failure: NonNullable<RunModel["failure"]>;
  readonly steps: readonly RunStep[];
}): ReactNode {
  const quiet = failure.own || failure.bound === true;
  const did = didWords(steps.filter((step) => step.kind !== "left")).join(", ");
  const text =
    failure.bound === true && did !== "" ? `${failure.text} · ${did} so far` : failure.text;
  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-2 rounded-md px-3 py-2 ${
        quiet ? `border ${borderDefault} ${surfaceMutedBg}` : calloutDangerBg
      }`}
      data-plan-end={failure.bound === true ? "bound" : failure.own ? "stopped" : "failed"}
    >
      <p className={`min-w-0 flex-1 text-sm ${textPrimaryOnSurface}`}>{text}</p>
      {failure.action === undefined ? null : (
        <Button onClick={failure.action.run} variant="secondary">
          {failure.action.label}
        </Button>
      )}
      {failure.deep === undefined ? null : (
        <Button onClick={failure.deep.run} variant="secondary">
          {failure.deep.label}
        </Button>
      )}
    </div>
  );
}

export interface RunViewProps {
  readonly children?: ReactNode;
  readonly model: RunModel;
  readonly onScroll?: () => void;
  readonly viewRef: Ref<HTMLDivElement>;
}

export function RunView({ children, model, onScroll, viewRef }: RunViewProps): ReactNode {
  const { plan, phase } = model;
  const said = saidNow(model);
  return (
    <div
      className="group/turn flex min-h-20 min-w-0 flex-1 flex-col gap-3 overflow-y-auto p-3"
      data-plan-scroll=""
      data-testid="plan-run"
      onScroll={onScroll}
      ref={viewRef}
    >
      {children}
      <RequestHeading corrections={model.corrections} now words={model.words} />
      <Steps model={model} />
      {model.carried === undefined ? null : (
        <p className={`min-w-0 break-words text-sm ${inlineWarningText}`} data-plan-carried="">
          {model.carried}
        </p>
      )}
      {phase === "review" && model.changed.size > 0 ? (
        <p
          className={`min-w-0 rounded-md px-3 py-2 text-sm ${calloutDangerBg} ${textPrimaryOnSurface}`}
          data-plan-moved=""
        >
          {PLAN_MOVED_WORDS}
        </p>
      ) : null}
      <RunBlocks model={model} />
      {model.answer === undefined ? null : <RunWords model={model} words={model.answer} />}
      {plan === undefined ||
      phase === "working" ||
      phase === "question" ||
      phase === "failure" ? null : (
        <PlanList model={model} now plan={plan} />
      )}
      {hiddenShown(model) ? <HiddenPlan model={model} /> : null}
      {said === undefined ? null : <RunWords model={model} words={said} />}
      <RunFoot model={model} />
      {(phase === "failure" || phase === "result") && model.failure !== undefined ? (
        <RunEnd failure={model.failure} steps={model.steps} />
      ) : null}
      {model.lost === undefined ? null : (
        <p className={`text-sm ${textSecondaryOnSurface}`} data-plan-lost="">
          {model.lost}
        </p>
      )}
      {model.note === undefined ? null : (
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <p className={`min-w-0 flex-1 text-sm ${dangerText}`}>{model.note}</p>
          {model.noteAction === undefined ? null : (
            <Button onClick={model.noteAction.run} variant="secondary">
              {model.noteAction.label}
            </Button>
          )}
        </div>
      )}
      {model.hint === undefined ? null : (
        <p className={`text-sm ${textSecondaryOnSurface}`}>{model.hint}</p>
      )}
      <p aria-live="polite" className="sr-only" role="status">
        {model.lost ?? model.hint ?? <SpokenStatus model={model} />}
      </p>
    </div>
  );
}

const KEPT_SHOWN = 3;

const KEPT_LEADS: Readonly<Record<Exclude<RunPhase, "result">, string>> = {
  failure: "Stopped",
  landing: "Making the changes",
  question: "A question for you",
  rejected: "Nothing changed",
  review: "Your plan waits",
  working: "Working on",
};

function keptLead(run: ChangeRun | undefined): string | undefined {
  if (run === undefined) return undefined;
  const { ended, phase } = phaseOf(run);
  if (!ended) return undefined;
  if (phase !== "result" && run.state === "failed") return "Failed";
  if (phase === "question" && run.line === "ask") return "Answered";
  if (phase !== "result") return KEPT_LEADS[phase];
  return run.plan === undefined ? "Done" : resultWords(run.plan);
}

export interface KeptLine {
  readonly id: string;
  readonly onOpen: () => void;
  readonly typed: string;
}

export interface KeptRun {
  readonly lines: readonly KeptLine[];
}

function KeptLineItem({ line }: { readonly line: KeptLine }): ReactNode {
  const statusId = useId();
  const { gone, lost, run } = useRunRead(line.id);
  const failed = failureKept(run);
  const ends = gone || failed === "expired";
  useEffect(() => {
    if (gone) markGone(line.id);
    else if (failed === "expired") forgetRun(line.id);
  }, [failed, gone, line.id]);
  if (ends) return null;
  const lead = keptLead(run);
  const asked = `“${run?.words ?? line.typed}”`;
  const status = lead === undefined ? asked : `${lead}: ${asked}`;
  return (
    <li className="flex min-w-0 items-center gap-2 px-3 py-2" data-testid="kept-run">
      <p
        className={`min-w-0 flex-1 truncate ${textSecondaryOnSurface}`}
        id={statusId}
        title={status}
      >
        {status}
        {lost === undefined ? "" : ` · ${lost}`}
      </p>
      <Button aria-describedby={statusId} onClick={line.onOpen} variant="secondary-compact">
        Open
      </Button>
      {failed === "kept" ? (
        <Button
          aria-describedby={statusId}
          onClick={() => forgetRun(line.id)}
          variant="secondary-compact"
        >
          Hide
        </Button>
      ) : null}
    </li>
  );
}

export function KeptRunLine({ lines }: KeptRun): ReactNode {
  const [all, setAll] = useState(false);
  const shown = all ? lines : lines.slice(0, KEPT_SHOWN);
  const more = lines.length - shown.length;
  return (
    <div className={`border-t text-sm ${borderDefault} ${surfaceMutedBg}`} data-testid="kept-runs">
      <ul aria-label="Your runs in this tab" className="min-w-0">
        {shown.map((line) => (
          <KeptLineItem key={line.id} line={line} />
        ))}
      </ul>
      {more === 0 ? null : (
        <div className="px-3 pb-2">
          <Button onClick={() => setAll(true)} variant="link">
            {`and ${more} more`}
          </Button>
        </div>
      )}
    </div>
  );
}
