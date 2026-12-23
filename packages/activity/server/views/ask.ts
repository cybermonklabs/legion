import { z } from "zod";
import { defaultRoot } from "../../shared/types";
import { ApiValidationError, readApiBody } from "../api-input";
import {
  AskFailure,
  type AskReceipt,
  type AskScope,
  type AskStage,
  askReceipt,
  runAsk,
} from "../ask";
import { askDependencies } from "../ask-runtime";
import { RequestError, type Route } from "../routes";

function problem(status: number, stage: AskStage, message: string, receipt?: AskReceipt) {
  return Response.json(
    { error: message, message, stage, ...(receipt ? { receipt } : {}) },
    { status }
  );
}

function selectedTree(url: URL, question: string) {
  if (/\b(?:across (?:the )?fleet|across all projects|fleet-wide)\b/i.test(question))
    return new URLSearchParams();
  if (url.searchParams.has("root") || url.searchParams.has("related")) return url.searchParams;
  const params = new URLSearchParams();
  if (/\b(?:sub)?trees?\b/i.test(question)) {
    const [root, ...related] = [
      ...new Set(question.match(/\b[A-Z][A-Z0-9]{0,23}-[1-9]\d{0,11}\b/g) ?? []),
    ];
    if (root) {
      params.set("root", root);
      params.set("related", related.join(","));
    }
  }
  return params;
}

export const askRoute: Route = {
  method: "POST",
  path: "/api/ask",
  async handle({ request, url, store, tree }) {
    const { question, from, to } = await readApiBody("ask", request);
    if (from && Date.parse(from) >= (to ? Date.parse(to) : Date.now())) {
      throw new ApiValidationError([
        {
          field: "from",
          received: from,
          message: `from must be before to (which defaults to now); got ${JSON.stringify(from)}.`,
        },
      ]);
    }
    const query = selectedTree(url, question);
    const scoped = query.has("root") || query.has("related");
    const roots = scoped
      ? [
          query.get("root") ?? defaultRoot,
          ...query
            .getAll("related")
            .flatMap((value) => value.split(","))
            .filter(Boolean),
        ]
      : [];
    if (
      !process.env.ACTIVITY_MODEL_GATEWAY_URL ||
      !process.env.ACTIVITY_ASK_MODEL ||
      (!process.env.ACTIVITY_MODEL_GATEWAY_AUDIENCE && !process.env.ACTIVITY_MODEL_TOKEN_FILE)
    ) {
      return problem(
        503,
        "configuration",
        "Ask is unavailable because its model gateway is not configured.",
        askReceipt({ question, from, to }, roots)
      );
    }
    let scope: AskScope | undefined;
    if (scoped) {
      try {
        const resolved = await tree(store, query, request.signal);
        scope = {
          rootKey: resolved.root,
          relatedRoots: resolved.relatedRoots,
          issueKeys: resolved.nodes.map((node) => node.key),
        };
      } catch (error) {
        if (request.signal.aborted) throw error;
        const receipt = askReceipt({ question, from, to }, roots);
        receipt.controls.push({ stage: "scope", outcome: "failed" });
        if (error instanceof RequestError)
          return problem(error.status, "scope", error.message, receipt);
        if (error instanceof z.ZodError)
          return problem(400, "scope", "Invalid issue key in the tree scope.", receipt);
        return problem(502, "scope", "The issue tree could not be read.", receipt);
      }
    }
    try {
      return Response.json(
        await runAsk({ question, scope, from, to }, askDependencies(store), request.signal)
      );
    } catch (error) {
      if (request.signal.aborted) throw error;
      if (error instanceof AskFailure)
        return problem(502, error.stage, error.message, error.receipt);
      return problem(
        502,
        "execute",
        "Ask could not complete the read.",
        askReceipt({ question, from, to, scope })
      );
    }
  },
};
