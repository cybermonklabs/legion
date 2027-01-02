import type { AgentStreamSettingsReported } from "@legion/contracts";
import {
  Select,
  SelectGroup,
  SelectGroupLabel,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";
import { type ReactNode, useMemo, useState } from "react";
import { flushSync } from "react-dom";
import { pillClassName } from "../../components/Pill";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import type { SessionSettingsView } from "./conversation";
import type { SwitchRequest, SwitchStatus } from "./use-session-switch";

function withCurrent(list: readonly string[], current: string | undefined): readonly string[] {
  return current === undefined || list.includes(current) ? list : [...list, current];
}

type Labels = Readonly<Record<string, string>>;

function labelsOf(labels: unknown): Labels | undefined {
  if (typeof labels !== "object" || labels === null || Array.isArray(labels)) return undefined;
  const kept = Object.entries(labels).filter(
    (entry): entry is [string, string] => typeof entry[1] === "string"
  );
  return kept.length === 0 ? undefined : Object.fromEntries(kept);
}

function labelOf(labels: Labels | undefined, value: string): string {
  return labels !== undefined && Object.hasOwn(labels, value) ? (labels[value] ?? value) : value;
}

function modelOptions(
  models: readonly string[],
  current: string | undefined
): { readonly loose: string[]; readonly groups: Map<string, string[]> } {
  const offered = withCurrent(models, current);
  const loose: string[] = [];
  const groups = new Map<string, string[]>();
  for (const id of offered) {
    const slash = id.indexOf("/");
    if (slash <= 0) {
      loose.push(id);
      continue;
    }
    const provider = id.slice(0, slash);
    const group = groups.get(provider);
    if (group === undefined) groups.set(provider, [id]);
    else group.push(id);
  }
  return { groups, loose };
}

function choice(labels: Labels | undefined): (value: string) => ReactNode {
  return (value) => (
    <SelectItem key={value} value={value}>
      {labelOf(labels, value)}
    </SelectItem>
  );
}

function Picker({
  children,
  label,
  labels,
  onPick,
  pending,
  placeholder,
  shownTestId,
  testId,
  value,
}: {
  children: ReactNode;
  label: string;
  labels: Labels | undefined;
  onPick: (value: string) => void;
  pending: boolean;
  placeholder: string;
  shownTestId: string;
  testId: string;
  value: string | null;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <Select<string>
      items={labels}
      onOpenChange={setOpen}
      onValueChange={(picked, details) => {
        if (details.reason !== "item-press") {
          details.cancel();
          return;
        }
        if (picked !== null && picked !== value) onPick(picked);
      }}
      open={open}
      readOnly={pending && open}
      value={value}
    >
      <span className="flex max-w-56 shrink-0">
        <SelectTrigger
          aria-disabled={pending || undefined}
          aria-label={label}
          data-testid={testId}
          onKeyDown={(event) => {
            if (open || event.key.length !== 1 || event.key === " ") return;
            if (event.ctrlKey || event.metaKey || event.altKey) return;
            flushSync(() => setOpen(true));
          }}
          sizing="content"
          wordsTitle={value === null ? undefined : labelOf(labels, value)}
        >
          <SelectValue data-testid={shownTestId} placeholder={placeholder} />
        </SelectTrigger>
      </span>
      <SelectPopup align="start" aria-label={label}>
        {children}
      </SelectPopup>
    </Select>
  );
}

export function SessionSettings({
  onPick,
  pending,
  view,
}: {
  onPick: (request: SwitchRequest) => void;
  pending: boolean;
  view: SessionSettingsView;
}): ReactNode {
  const model = view.reported ? view.settings.model : view.model;
  const modelLabels = view.reported ? labelsOf(view.settings.modelLabels) : undefined;
  return (
    <>
      {view.reported && view.modelPicker ? (
        <ModelPicker
          current={model}
          labels={modelLabels}
          models={view.settings.models}
          onPick={onPick}
          pending={pending}
        />
      ) : model === undefined ? null : (
        <span
          className={`${pillClassName("label")} max-w-56 shrink-0`}
          data-testid="agent-session-model"
        >
          <TruncatedText className="min-w-0" title={labelOf(modelLabels, model)}>
            {labelOf(modelLabels, model)}
          </TruncatedText>
        </span>
      )}
      {view.reported ? (
        <ThinkingControl
          offered={view.thinkingPicker}
          onPick={onPick}
          pending={pending}
          thinking={view.settings.thinking}
        />
      ) : null}
    </>
  );
}

export function SessionSwitchLines({
  notice,
  status,
}: {
  notice: string | undefined;
  status: SwitchStatus | undefined;
}): ReactNode {
  return (
    <>
      {status === undefined ? null : (
        <p
          className={`mt-1 text-xs break-words whitespace-pre-wrap ${textMutedOnCanvas}`}
          data-testid="agent-switch-status"
          role="status"
        >
          {status.words}
          {status.reply === undefined ? null : (
            <MarkdownBody
              taskComments={WHOLE_TEXT}
              markdown={status.reply.body}
              source={textSourceOf(
                "message",
                status.reply.id,
                undefined,
                status.reply.questionDocument,
                status.reply.author.kind
              )}
              surface="session-switch-answer"
              tree={status.reply.tree}
              variant="inline"
              wholeText
            />
          )}
        </p>
      )}
      {notice === undefined ? null : (
        <p className={`mt-1 text-xs ${textMutedOnCanvas}`} data-testid="agent-settings-notice">
          {notice}
        </p>
      )}
    </>
  );
}

function ModelPicker({
  current,
  labels,
  models,
  onPick,
  pending,
}: {
  current: string | undefined;
  labels: Labels | undefined;
  models: readonly string[];
  onPick: (request: SwitchRequest) => void;
  pending: boolean;
}): ReactNode {
  const { groups, loose } = useMemo(() => modelOptions(models, current), [models, current]);
  return (
    <Picker
      label="Model"
      labels={labels}
      onPick={(value) => onPick({ kind: "model", value })}
      pending={pending}
      placeholder="no model selected"
      shownTestId="agent-session-model"
      testId="agent-model-picker"
      value={current ?? null}
    >
      {loose.map(choice(labels))}
      {[...groups].map(([provider, ids]) => (
        <SelectGroup key={provider}>
          <SelectGroupLabel>{provider}</SelectGroupLabel>
          {ids.map(choice(labels))}
        </SelectGroup>
      ))}
    </Picker>
  );
}

function ThinkingControl({
  offered,
  onPick,
  pending,
  thinking,
}: {
  offered: boolean;
  onPick: (request: SwitchRequest) => void;
  pending: boolean;
  thinking: AgentStreamSettingsReported["thinking"];
}): ReactNode {
  if (thinking === null) {
    return (
      <span
        className={`shrink-0 whitespace-nowrap text-xs ${textMutedOnCanvas}`}
        data-testid="agent-session-thinking"
      >
        no adjustable thinking
      </span>
    );
  }
  const labels = labelsOf(thinking.labels);
  if (!offered) {
    return (
      <span
        className={`${pillClassName("label")} shrink-0`}
        data-testid="agent-session-thinking"
        title="Thinking level"
      >
        {thinking.level === null ? "model default" : labelOf(labels, thinking.level)}
      </span>
    );
  }
  return (
    <Picker
      label="Thinking level"
      labels={labels}
      onPick={(value) => onPick({ kind: "thinking", value })}
      pending={pending}
      placeholder="model default"
      shownTestId="agent-session-thinking"
      testId="agent-thinking-picker"
      value={thinking.level}
    >
      {withCurrent(thinking.levels, thinking.level ?? undefined).map(choice(labels))}
    </Picker>
  );
}
