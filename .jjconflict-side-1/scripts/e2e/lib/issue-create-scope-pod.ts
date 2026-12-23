import { brokerTokenClient } from "../../../packages/cipher-client/src/environment";

try {
  const [path, project, title, parent] = process.argv.slice(2);
  const {
    DISPATCH_SESSION_ID: session,
    DISPATCH_URL: origin,
    DISPATCH_TOKEN_BROKER: broker,
  } = process.env;
  if (
    !session ||
    !origin ||
    broker !== "1" ||
    !project ||
    !title ||
    (path !== "/api/v1/issues" && path !== "/api/v2/issues")
  ) {
    throw new Error("invalid probe inputs");
  }
  const made = await brokerTokenClient(process.env, session);
  if (!made) throw new Error("missing broker client");
  try {
    const target = new URL(path, origin).href;
    const signal = AbortSignal.timeout(30_000);
    const { accessToken } = await made.client.token(signal, { waitForReady: true });
    const proof = await made.client.key.proof({ method: "POST", url: target, accessToken });
    const response = await fetch(target, {
      method: "POST",
      signal,
      redirect: "manual",
      headers: {
        Authorization: `DPoP ${accessToken}`,
        DPoP: proof,
        "Content-Type": "application/json",
        "Idempotency-Key": crypto.randomUUID(),
      },
      body: JSON.stringify({
        project,
        title,
        force: true,
        ...(parent ? { parent } : {}),
        actor: { kind: "session", id: session },
      }),
    });
    await response.body?.cancel();
    console.log(JSON.stringify({ status: response.status, session }));
  } finally {
    made.client.close();
  }
} catch {
  // Upstream diagnostics can carry the pod's private credentials.
  console.error("issue-create pod request did not complete");
  process.exitCode = 1;
}
