import { z } from "zod";
import { EnvelopeSchema } from "./envelope";
import { LEGION_NOTICE_TOPIC_PREFIX } from "./subject";

export function legionAgentHandoffSubject(project: string, session: string): string {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${project}.agents.${session}`;
}

export const LegionAgentHandoffSchema = z
  .object({
    original_topic: z.string().min(1),
    target_session: z.string().min(1),
    role_token: z.string().min(1),
    project: z.string().min(1),
    envelope: EnvelopeSchema,
  })
  .strict();

export type LegionAgentHandoff = z.infer<typeof LegionAgentHandoffSchema>;
