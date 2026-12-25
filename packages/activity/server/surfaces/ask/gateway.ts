import { z } from "zod";
import { HttpError } from "../../http";

const metadataIdentity =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity";
const reply = z.object({
  choices: z.tuple([z.object({ message: z.object({ content: z.string() }) })]).rest(z.unknown()),
});

export type Complete = (system: string, input: string, signal: AbortSignal) => Promise<unknown>;
type Request = (url: URL, options: RequestInit) => Promise<Response>;

export function gatewayModel(
  env: NodeJS.ProcessEnv = process.env,
  request: Request = fetch
): Complete {
  return async (system, input, signal) => {
    const address = env.ACTIVITY_MODEL_GATEWAY_URL;
    const model = env.ACTIVITY_ASK_MODEL;
    const tokenFile = env.ACTIVITY_MODEL_TOKEN_FILE;
    const audience = env.ACTIVITY_MODEL_GATEWAY_AUDIENCE;
    if (!address || !model)
      throw new HttpError(
        503,
        "model_unavailable",
        "Configure the Ask model gateway before using model plans."
      );

    const endpoint = new URL(address);
    if (endpoint.protocol !== "https:" || endpoint.username || endpoint.password)
      throw new HttpError(
        503,
        "model_unavailable",
        "The model gateway must use HTTPS without credentials in its URL."
      );
    endpoint.pathname = `${endpoint.pathname.replace(/\/(?:v1\/?)?$/, "")}/v1/chat/completions`;
    if (tokenFile && audience)
      throw new HttpError(
        503,
        "model_unavailable",
        "Configure one model gateway identity: a token file or a metadata audience."
      );
    let bearer: string;
    if (tokenFile) {
      bearer = (await Bun.file(tokenFile).text()).trim();
    } else if (audience) {
      const url = new URL(metadataIdentity);
      url.searchParams.set("audience", audience);
      url.searchParams.set("format", "full");
      const identity = await request(url, {
        headers: { "Metadata-Flavor": "Google" },
        signal: AbortSignal.any([signal, AbortSignal.timeout(5_000)]),
        redirect: "error",
      });
      if (!identity.ok) {
        await identity.body?.cancel();
        throw new HttpError(503, "model_unavailable", "The model gateway identity request failed.");
      }
      bearer = (await identity.text()).trim();
    } else {
      throw new HttpError(503, "model_unavailable", "Configure a model gateway identity.");
    }
    if (!/^[A-Za-z0-9._~-]+$/.test(bearer))
      throw new HttpError(503, "model_unavailable", "The model gateway identity is invalid.");

    const headers = new Headers({
      Authorization: `Bearer ${bearer}`,
      "Content-Type": "application/json",
    });
    if (env.LEGION_TREE && env.LEGION_ISSUE && env.LEGION_ROLE)
      headers.set(
        "x-litellm-tags",
        `legion-tree:${env.LEGION_TREE},legion-issue:${env.LEGION_ISSUE},legion-role:${env.LEGION_ROLE}`
      );
    const response = await request(endpoint, {
      method: "POST",
      headers,
      signal: AbortSignal.any([signal, AbortSignal.timeout(95_000)]),
      redirect: "error",
      body: JSON.stringify({
        model,
        messages: [
          { role: "system", content: system },
          { role: "user", content: input },
        ],
        response_format: { type: "json_object" },
        max_completion_tokens: 4_096,
        reasoning_effort: "low",
      }),
    });
    if (!response.ok) {
      await response.body?.cancel();
      throw new HttpError(
        502,
        "model_failed",
        `The model gateway returned HTTP ${response.status}.`
      );
    }
    try {
      const data = reply.parse(await response.json());
      return JSON.parse(data.choices[0].message.content) as unknown;
    } catch {
      signal.throwIfAborted();
      throw new HttpError(502, "model_failed", "The model did not return a JSON object.");
    }
  };
}
