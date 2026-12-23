import { z } from "zod";
import { type AskScope, runAsk } from "../ask";
import { askDependencies } from "../ask-runtime";
import { RequestError, type Route } from "../routes";

const requestBody = z
  .object({
    question: z.string().trim().min(1).max(2_000),
    from: z.iso.datetime().optional(),
    to: z.iso.datetime().optional(),
  })
  .refine(
    ({ from, to }) =>
      (!from && !to) || (Boolean(from && to) && Date.parse(from ?? "") < Date.parse(to ?? ""))
  );

export const askRoute: Route = {
  method: "POST",
  path: "/api/ask",
  async handle({ request, url, store, tree }) {
    if (!request.headers.get("content-type")?.startsWith("application/json"))
      throw new RequestError(415, "Send a JSON question.");
    const body = await request.json().catch(() => null);
    const fields = requestBody.safeParse(body);
    if (!fields.success)
      throw new RequestError(
        400,
        "Send a question (up to 2,000 characters) and, optionally, an ordered UTC time window."
      );
    if (
      !process.env.ACTIVITY_MODEL_GATEWAY_URL ||
      !process.env.ACTIVITY_ASK_MODEL ||
      (!process.env.ACTIVITY_MODEL_GATEWAY_AUDIENCE && !process.env.ACTIVITY_MODEL_TOKEN_FILE)
    ) {
      throw new RequestError(
        503,
        "Ask is unavailable because its model gateway is not configured."
      );
    }
    const { question, from, to } = fields.data;
    let scope: AskScope | undefined;
    if (url.searchParams.has("root") || url.searchParams.has("related")) {
      const resolved = await tree(store, url.searchParams, request.signal);
      scope = {
        rootKey: resolved.root,
        relatedRoots: resolved.relatedRoots,
        issueKeys: resolved.nodes.map((node) => node.key),
      };
    }
    try {
      return Response.json(
        await runAsk({ question, scope, from, to }, askDependencies(store), request.signal)
      );
    } catch (error) {
      if (request.signal.aborted) throw error;
      throw new RequestError(
        502,
        "Ask could not complete a read. Try a more specific question or a shorter time window."
      );
    }
  },
};
