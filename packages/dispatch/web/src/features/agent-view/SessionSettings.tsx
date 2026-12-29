import type { AgentStreamSettingsReported } from "@legion/contracts";
import {
  Icon,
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
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { textMutedOnCanvas } from "../../theme/classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import type { SessionSettingsView } from "./conversation";
import type { SwitchRequest, SwitchStatus } from "./use-session-switch";

function withCurrent(list: readonly string[], current: string | undefined): readonly string[] {
  return current === undefined || list.includes(current) ? list : [...list, current];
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

function choice(value: string): ReactNode {
  return (
    <SelectItem key={value} value={value}>
      {value}
    </SelectItem>
  );
}

function Picker({
  children,
  label,
  onPick,
  pending,
  placeholder,
  shownTestId,
  testId,
  title,
  value,
}: {
  children: ReactNode;
  label: string;
  onPick: (value: string) => void;
  pending: boolean;
  placeholder: string;
  shownTestId: string;
  testId: string;
  title?: string;
  value: string | null;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <Select<string>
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
      <SelectTrigger
        aria-disabled={pending || undefined}
        aria-label={label}
        className="max-w-56 shrink-0"
        data-testid={testId}
        onKeyDown={(event) => {
          if (open || event.key.length !== 1 || event.key === " ") return;
          if (event.ctrlKey || event.metaKey || event.altKey || inputMethodKey(event)) return;
          flushSync(() => setOpen(true));
        }}
        sizing="content"
        title={title}
      >
        <SelectValue
          className="min-w-0 truncate"
          data-testid={shownTestId}
          placeholder={placeholder}
        />
        <Icon name="chevron-down" />
      </SelectTrigger>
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
  return (
    <>
      {view.reported && view.modelPicker ? (
        <ModelPicker
          current={model}
          models={view.settings.models}
          onPick={onPick}
          pending={pending}
        />
      ) : model === undefined ? null : (
        <span
          className={`${pillClassName("label")} max-w-56 shrink-0`}
          data-testid="agent-session-model"
        >
          <TruncatedText className="min-w-0" title={model}>
            {model}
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
                status.reply.questionDocument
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
  models,
  onPick,
  pending,
}: {
  current: string | undefined;
  models: readonly string[];
  onPick: (request: SwitchRequest) => void;
  pending: boolean;
}): ReactNode {
  const { groups, loose } = useMemo(() => modelOptions(models, current), [models, current]);
  return (
    <Picker
      label="Model"
      onPick={(value) => onPick({ kind: "model", value })}
      pending={pending}
      placeholder="no model selected"
      shownTestId="agent-session-model"
      testId="agent-model-picker"
      title={current}
      value={current ?? null}
    >
      {loose.map(choice)}
      {[...groups].map(([provider, ids]) => (
        <SelectGroup key={provider}>
          <SelectGroupLabel>{provider}</SelectGroupLabel>
          {ids.map(choice)}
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
  if (!offered) {
    return (
      <span
        className={`${pillClassName("label")} shrink-0`}
        data-testid="agent-session-thinking"
        title="Thinking level"
      >
        {thinking.level ?? "model default"}
      </span>
    );
  }
  return (
    <Picker
      label="Thinking level"
      onPick={(value) => onPick({ kind: "thinking", value })}
      pending={pending}
      placeholder="model default"
      shownTestId="agent-session-thinking"
      testId="agent-thinking-picker"
      value={thinking.level}
    >
      {withCurrent(thinking.levels, thinking.level ?? undefined).map(choice)}
    </Picker>
  );
}
