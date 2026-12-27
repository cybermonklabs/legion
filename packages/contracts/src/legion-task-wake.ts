import { z } from "zod";

const taskWake = z.object({
  legionTask: z.object({ deliveryId: z.string().min(1) }),
});

/**
 * The delivery id in the payload of the Envoy message that wakes an agent for its task, or
 * undefined for any other message. The daemon sends it to the agent's session. It carries no text
 * and no authority: whoever sent it, all it may cause is that the plugin asks the daemon what the
 * agent should be doing (`LegionClaimTaskRequest`'s `read` form) and acts on that answer alone.
 */
export function legionTaskWake(payload: string | undefined): string | undefined {
  if (payload === undefined) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(payload);
  } catch {
    return undefined;
  }
  const wake = taskWake.safeParse(value);
  return wake.success ? wake.data.legionTask.deliveryId : undefined;
}
