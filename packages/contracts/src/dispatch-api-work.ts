import { z } from "zod";

export const EngineArchitectKindSchema = z.enum(["root", "child"]);

export const EngineKeyedSessionLostStartingSchema = z.object({
  state: z.literal("starting"),
  cause: z.literal("keyed_session_lost"),
  request_id_of_session: z.uuid(),
});
