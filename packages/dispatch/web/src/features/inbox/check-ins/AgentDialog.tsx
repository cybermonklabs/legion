import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useMemo, useState } from "react";

import { MultiSelect } from "../../../components/MultiSelect";
import { QueryError, type QueryErrorProps } from "../../../components/QueryError";
import { inputClasses } from "../../../theme/shell-classes";
import { useCachedAgentText } from "../../refs/AgentName";
import { useAgentRows } from "../../refs/agent-registry";
import { type MentionOption, mentionOptions } from "../../refs/party-options";
import { commentQuery } from "../../refs/reference-target";
import { ModalForm } from "../../shell/ModalForm";

export function useAgentChoices(threadId: string): readonly MentionOption[] {
  const text = useCachedAgentText();
  const live = useAgentRows();
  const thread = useQuery({ ...commentQuery(threadId), enabled: false }).data;
  return useMemo(() => {
    const sessions = mentionOptions(live.agents, text).filter(
      (option) => option.target === `session:${option.sessionId}`
    );
    const writes = [...(thread?.replies ?? []), ...(thread === undefined ? [] : [thread.comment])];
    const last = writes
      .filter((write) => write.author.kind === "session")
      .sort((one, other) => Date.parse(other.created_at) - Date.parse(one.created_at))[0];
    const lastId = last?.author.id;
    return [
      ...sessions.filter((option) => option.sessionId === lastId),
      ...sessions.filter((option) => option.sessionId !== lastId),
    ];
  }, [live.agents, text, thread]);
}

export function AgentDialog({
  chosen,
  failure,
  onCancel,
  onChoose,
  pending,
  restoreFocusTo,
  submitLabel,
  threadId,
}: {
  chosen: string | undefined;
  failure?: Pick<QueryErrorProps, "message" | "onRetry"> | undefined;
  onCancel: () => void;
  onChoose: (sessionId: string) => void;
  pending: boolean;
  restoreFocusTo?: () => HTMLElement | undefined;
  submitLabel: string;
  threadId: string;
}): ReactNode {
  const options = useAgentChoices(threadId);
  const [picked, setPicked] = useState(chosen);
  const [open, setOpen] = useState(false);
  const current = picked ?? options[0]?.sessionId;
  const bySession = useMemo(
    () => new Map(options.map((option) => [option.sessionId, option])),
    [options]
  );
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (current !== undefined && !pending) onChoose(current);
  };
  return (
    <ModalForm
      onCancel={onCancel}
      onSubmit={submit}
      restoreFocusTo={restoreFocusTo}
      title="The agent for this check-in"
    >
      <div className="flex min-w-0 flex-col gap-1 text-sm font-medium" data-check-in-agent="">
        <span aria-hidden="true">Agent</span>
        <MultiSelect
          emptyMessage="No agent matches that."
          label="Agent"
          mode="single"
          onOpenChange={setOpen}
          onPick={setPicked}
          open={open}
          optionDetail={(sessionId) => bySession.get(sessionId)?.detail}
          optionLabel={(sessionId) => bySession.get(sessionId)?.title}
          options={options.map((option) => option.sessionId)}
          searchLabel="Find an agent"
          searchPlaceholder="Find an agent"
          size="compact"
          triggerClassName={`w-full rounded-lg border text-left text-sm font-normal ${inputClasses(false)}`}
          value={current}
        />
      </div>
      {failure === undefined ? null : <QueryError {...failure} />}
      <div className="flex items-center justify-end gap-2">
        <Button onClick={onCancel}>Cancel</Button>
        <Button
          pending={pending}
          refused={current === undefined ? "Choose an agent first." : undefined}
          type="submit"
          variant="primary"
        >
          {submitLabel}
        </Button>
      </div>
    </ModalForm>
  );
}
