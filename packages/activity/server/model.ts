import type { Complete } from "./ask";

const metadataIdentity =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity";

export function gatewayModel(env = process.env): Complete {
  return async (system, input, signal) => {
    const address = env.ACTIVITY_MODEL_GATEWAY_URL;
    const model = env.ACTIVITY_ASK_MODEL;
    if (!address || !model)
      throw new Error("Set ACTIVITY_MODEL_GATEWAY_URL and ACTIVITY_ASK_MODEL before using Ask.");
    const endpoint = new URL(address);
    if (endpoint.protocol !== "https:" || endpoint.username || endpoint.password)
      throw new Error("The model gateway URL must use HTTPS without credentials.");
    endpoint.pathname = `${endpoint.pathname.replace(/\/(?:v1\/?)?$/, "")}/v1/chat/completions`;
    const headers: Record<string, string> = { "Content-Type": "application/json" };
    let bearer: string;
    if (env.ACTIVITY_MODEL_TOKEN_FILE) {
      bearer = (await Bun.file(env.ACTIVITY_MODEL_TOKEN_FILE).text()).trim();
    } else {
      const audience = env.ACTIVITY_MODEL_GATEWAY_AUDIENCE;
      if (!audience)
        throw new Error("Set ACTIVITY_MODEL_GATEWAY_AUDIENCE or ACTIVITY_MODEL_TOKEN_FILE.");
      const url = new URL(metadataIdentity);
      url.searchParams.set("audience", audience);
      url.searchParams.set("format", "full");
      const timeout = AbortSignal.timeout(5_000);
      const identity = await fetch(url, {
        headers: { "Metadata-Flavor": "Google" },
        signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
        redirect: "error",
      });
      if (!identity.ok) throw new Error("The model gateway identity could not be read.");
      bearer = (await identity.text()).trim();
    }
    if (!bearer || !/^[A-Za-z0-9._~-]+$/.test(bearer))
      throw new Error("The model gateway identity is invalid.");
    headers.Authorization = `Bearer ${bearer}`;
    if (env.LEGION_TREE && env.LEGION_ISSUE && env.LEGION_ROLE) {
      headers["x-litellm-tags"] =
        `legion-tree:${env.LEGION_TREE},legion-issue:${env.LEGION_ISSUE},legion-role:${env.LEGION_ROLE}`;
    }
    const timeout = AbortSignal.timeout(95_000);
    const response = await fetch(endpoint, {
      method: "POST",
      headers,
      signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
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
      throw new Error(`The model gateway returned HTTP ${response.status}.`);
    }
    const data: { choices?: { message?: { content?: unknown } }[] } = await response.json();
    const text = data.choices?.[0]?.message?.content;
    if (typeof text !== "string") throw new Error("The model did not return an answer.");
    try {
      return JSON.parse(text) as unknown;
    } catch {
      throw new Error("The model answer was not a JSON object.");
    }
  };
}
