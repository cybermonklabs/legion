import type { AgentStreamSettingsReported } from "@legion/contracts";
import {
  Select,
  SelectGroup,
  SelectGroupLabel,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Tooltip,
} from "@legion/design";
import { pillClassName } from "@legion/design/components/Pill";
import { useTooltips } from "@legion/design/components/surface";
import { TruncatedText } from "@legion/design/components/TruncatedText";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import { type ReactNode, useMemo, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { MarkdownBody } from "../refs/MarkdownBody";
import { textSourceOf } from "../refs/text-references";
import type { SessionSettingsView } from "./conversation";
import type { SwitchRequest, SwitchStatus } from "./use-session-switch";

/** A long model id is clipped only in the trigger; each option keeps the full id. The pickers
 *  stay together while the directory beside them takes the remaining room (INFRA-812, R6). */
const selectClasses =
  "min-h-8 w-auto max-w-56 min-w-0 shrink-0 truncate px-2 py-1 type-meta font-normal refused:opacity-50";

/** The values a picker offers: the session's list, with the current value added when the list
 *  lacks it (a fallback model can be one the session does not list), so the picker always shows
 *  what the session runs. */
function withCurrent(list: readonly string[], current: string | undefined): readonly string[] {
  return current === undefined || list.includes(current) ? list : [...list, current];
}

/** The models a picker offers (`withCurrent`), in the session's order, grouped by provider in the
 *  order each provider first appears. An id with no provider before a `/` stands on its own,
 *  outside every group. */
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

/**
 * Base UI owns matching, opening, highlighting and picking. A held switch refuses a pick but
 * leaves a keyboard choice open for Enter after release. Leaving or a new report drops only
 * this picker's choice; the trigger always shows what the session last reported.
 */
function SessionPicker({
  children,
  current,
  emptyLabel,
  label,
  onPick,
  pending,
  pickerTestId,
  valueTestId,
  values,
}: {
  children: ReactNode;
  current: string | undefined;
  emptyLabel: string;
  label: string;
  onPick: (value: string) => void;
  pending: boolean;
  pickerTestId: string;
  valueTestId: string | undefined;
  values: readonly string[];
}): ReactNode {
  const reported = current ?? "";
  const trigger = useRef<HTMLButtonElement>(null);
  const closeReason = useRef<string>("none");
  const [choice, setChoice] = useState<{
    from: string;
    open: boolean;
    candidate?: string;
  }>({ from: reported, open: false });
  const candidate =
    choice.from === reported && choice.candidate !== undefined && values.includes(choice.candidate)
      ? choice.candidate
      : undefined;
  if (choice.from !== reported || (choice.candidate !== undefined && candidate === undefined))
    setChoice({ from: reported, open: false });
  return (
    <Select<string>
      modal={false}
      onOpenChange={(open, details) => {
        if (!open && choice.open && details.reason === "trigger-press") {
          details.cancel();
          return;
        }
        // A keyboard pick while held must leave the library's highlighted choice available.
        if (!open && pending && details.reason === "item-press" && details.event.detail === 0) {
          details.cancel();
          return;
        }
        closeReason.current = details.reason;
        setChoice({ from: reported, open, candidate: open ? candidate : undefined });
      }}
      onValueChange={(value, details) => {
        details.cancel();
        if (value === null) return;
        if (details.reason === "none") {
          closeReason.current = details.reason;
          // Base UI synchronizes its selected index while closed. Seed it with the library's
          // match before opening in this same interaction; no second match or key is needed.
          flushSync(() => setChoice({ from: reported, open: false, candidate: value }));
          setChoice({ from: reported, open: true, candidate: value });
          return;
        }
        if (!pending && value !== reported) onPick(value);
      }}
      open={choice.from === reported && choice.open}
      restoreFocusTo={() =>
        closeReason.current === "outside-press" || closeReason.current === "focus-out"
          ? false
          : trigger.current
      }
      value={candidate ?? reported}
    >
      <Tooltip content={current} disabled={choice.open} keepTrigger>
        <SelectTrigger
          sizing="content"
          aria-disabled={pending || undefined}
          aria-label={label}
          className={selectClasses}
          data-testid={pickerTestId}
          onMouseDown={(event) => {
            if (!choice.open) return;
            // Keep the real highlighted option focused when its own trigger is clicked.
            event.preventDefault();
            event.preventBaseUIHandler();
          }}
          ref={trigger}
        >
          <SelectValue className="min-w-0 truncate" data-testid={valueTestId}>
            {() => current ?? emptyLabel}
          </SelectValue>
        </SelectTrigger>
      </Tooltip>
      <SelectPopup
        aria-label={label}
        className="max-h-72 max-w-[var(--available-width)] overflow-y-auto [overflow-wrap:anywhere]"
        side="top"
      >
        {current === undefined ? (
          <SelectItem disabled value="">
            {emptyLabel}
          </SelectItem>
        ) : null}
        {children}
      </SelectPopup>
    </Select>
  );
}

/**
 * The session's model and thinking level in the row under the message box, and the pickers that
 * switch them (INFRA-195). `view` is `sessionSettingsView`'s answer; a pick hands `onPick` what
 * was picked, and the page sends it. While a switch is pending the pickers are held
 * (`aria-disabled`): they keep focus and their keys still step, but nothing picks until the
 * switch ends. A picker's own keys only step its choice and `Enter` picks it (`SessionPicker`);
 * the values shown, once not being stepped, are the session's reported ones alone: a picker
 * snaps back to them, and moves only when the session reports the switch.
 *
 * This renders the pickers alone. The line about the latest switch and the notice that says why
 * a session shows less are `SessionSwitchLines`, which the page puts under the row rather than
 * in it.
 */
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

/**
 * What the latest switch is doing, and why a session shows less than the pickers: each on a
 * line of its own under the row the pickers sit in (INFRA-812, R6).
 *
 * Under the row rather than in it, because the row holds the seven parts R6 names and its facts
 * wrap as groups: a status sentence inside the row would be one more flex item among the
 * pickers, which shrinks to a sliver beside them and stacks a word per line, and on a 390 px
 * screen made the row taller than the transcript and pushed the message box under the keyboard.
 * A line under the row is read where it always was, at any width.
 *
 * Where the line quotes the session's reply, a stored message, the reply is drawn by the
 * renderer inline, as that message: the line is a paragraph of the page and in no link or
 * button, so a key or a mention in the reply is a link reading as its target's name (R6).
 */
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
          className={`mt-1 type-meta break-words whitespace-pre-wrap ${textMutedOnCanvas}`}
          data-testid="agent-switch-status"
          role="status"
        >
          {status.words}
          {status.reply === undefined ? null : (
            <MarkdownBody
              markdown={status.reply.body}
              source={textSourceOf("message", status.reply.id, undefined)}
              surface="session-switch-answer"
              tree={status.reply.tree}
              variant="inline"
            />
          )}
        </p>
      )}
      {notice === undefined ? null : (
        <p className={`mt-1 type-meta ${textMutedOnCanvas}`} data-testid="agent-settings-notice">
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
  const values = useMemo(() => [...loose, ...[...groups.values()].flat()], [groups, loose]);
  return (
    <SessionPicker
      current={current}
      emptyLabel="no model selected"
      label="Model"
      onPick={(value) => onPick({ kind: "model", value })}
      pending={pending}
      pickerTestId="agent-model-picker"
      valueTestId={current === undefined ? undefined : "agent-session-model"}
      values={values}
    >
      {loose.map((id) => (
        <SelectItem key={id} value={id}>
          {id}
        </SelectItem>
      ))}
      {[...groups].map(([provider, ids]) => (
        <SelectGroup key={provider}>
          <SelectGroupLabel>{provider}</SelectGroupLabel>
          {ids.map((id) => (
            <SelectItem key={id} value={id}>
              {id}
            </SelectItem>
          ))}
        </SelectGroup>
      ))}
    </SessionPicker>
  );
}

/** The session's thinking level: `no adjustable thinking` when the model has none, a pill where
 *  the session switches it only at its own terminal, and otherwise the picker. */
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
  const tooltips = useTooltips();
  if (thinking === null) {
    return (
      <span
        className={`shrink-0 whitespace-nowrap type-meta ${textMutedOnCanvas}`}
        data-testid="agent-session-thinking"
      >
        no adjustable thinking
      </span>
    );
  }
  if (!offered) {
    return (
      <Tooltip content="Thinking level">
        {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the pill's tooltip names what its level is, and no existing control owns it. */}
        <span
          className={`${pillClassName("label")} shrink-0`}
          data-testid="agent-session-thinking"
          tabIndex={tooltips ? 0 : undefined}
        >
          {thinking.level ?? "model default"}
        </span>
      </Tooltip>
    );
  }
  const current = thinking.level ?? undefined;
  const levels = withCurrent(thinking.levels, current);
  return (
    <SessionPicker
      current={current}
      emptyLabel="model default"
      label="Thinking level"
      onPick={(value) => onPick({ kind: "thinking", value })}
      pending={pending}
      pickerTestId="agent-thinking-picker"
      valueTestId="agent-session-thinking"
      values={levels}
    >
      {levels.map((level) => (
        <SelectItem key={level} value={level}>
          {level}
        </SelectItem>
      ))}
    </SessionPicker>
  );
}
