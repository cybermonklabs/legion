import type { AgentStreamSettingsReported } from "@legion/contracts";
import {
  type ChangeEvent,
  type KeyboardEvent,
  type ReactNode,
  useMemo,
  useRef,
  useState,
} from "react";
import { pillClassName } from "../../components/Pill";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import { inputClasses } from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import type { SessionSettingsView } from "./conversation";
import type { SwitchRequest, SwitchStatus } from "./use-session-switch";

const selectClasses = `min-h-8 max-w-56 min-w-0 shrink-0 truncate rounded-lg px-2 py-1 text-xs refused:opacity-50 ${inputClasses(false)}`;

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

function choice(value: string, selected: string | undefined, testId: string): ReactNode {
  return (
    <option data-testid={value === selected ? testId : undefined} key={value} value={value}>
      {value}
    </option>
  );
}

function useKeySteps(
  reported: string,
  held: boolean,
  pick: (value: string) => void
): {
  "aria-disabled": true | undefined;
  onBlur: () => void;
  onChange: (event: ChangeEvent<HTMLSelectElement>) => void;
  onKeyDown: (event: KeyboardEvent<HTMLSelectElement>) => void;
  onKeyPress: () => void;
  value: string;
} {
  const [step, setStep] = useState<{ from: string; value: string }>();
  const movedByKeyboard = useRef(false);
  const markKeyStep = () => {
    movedByKeyboard.current = true;
    setTimeout(() => {
      movedByKeyboard.current = false;
    }, 0);
  };
  const take = (value: string) => {
    if (held) return;
    setStep(undefined);
    if (value !== reported) pick(value);
  };
  return {
    "aria-disabled": held || undefined,
    onBlur: () => setStep(undefined),
    onChange: (event) => {
      if (movedByKeyboard.current) setStep({ from: reported, value: event.target.value });
      else take(event.target.value);
    },
    onKeyDown: (event) => {
      if (event.key !== "Enter") {
        markKeyStep();
        return;
      }
      event.preventDefault();
      take(event.currentTarget.value);
    },
    onKeyPress: markKeyStep,
    value: step !== undefined && step.from === reported ? step.value : reported,
  };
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
  const keySteps = useKeySteps(current ?? "", pending, (value) => onPick({ kind: "model", value }));
  return (
    <select
      aria-label="Model"
      className={selectClasses}
      data-testid="agent-model-picker"
      {...keySteps}
      title={current}
    >
      {current === undefined ? (
        <option disabled value="">
          no model selected
        </option>
      ) : null}
      {loose.map((id) => choice(id, current, "agent-session-model"))}
      {[...groups].map(([provider, ids]) => (
        <optgroup key={provider} label={provider}>
          {ids.map((id) => choice(id, current, "agent-session-model"))}
        </optgroup>
      ))}
    </select>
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
  const keySteps = useKeySteps(thinking?.level ?? "", pending, (value) =>
    onPick({ kind: "thinking", value })
  );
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
  const current = thinking.level ?? undefined;
  return (
    <select
      aria-label="Thinking level"
      className={selectClasses}
      data-testid="agent-thinking-picker"
      {...keySteps}
    >
      {thinking.level === null ? (
        <option data-testid="agent-session-thinking" disabled value="">
          model default
        </option>
      ) : null}
      {withCurrent(thinking.levels, current).map((level) =>
        choice(level, current, "agent-session-thinking")
      )}
    </select>
  );
}
