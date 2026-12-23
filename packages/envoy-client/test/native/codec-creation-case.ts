import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { SUBJECT_MAX_BYTES } from "@legion/contracts";
import {
  decodeCatchup,
  decodeEnvoyContextChallenge,
  decodeEnvoyContextPartAnswer,
  ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
  type EnvoyContextManifest,
  encodeCatchup,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { nativePeriods } from "../../src/native/clock";
import type { NativeSession } from "../../src/native/session";
import { catchupService } from "./catchup-service";
import { nativeCluster, useNativeClusterDirectory } from "./cluster";
import { drivenClock } from "./driven-clock";
import { mintingStart, writeGenerationKey } from "./generation-key";
import { hostStandIn } from "./host-stand-in";
import { clusterHooks, startSession, TOKEN } from "./session-harness";

export const CREATION_CODEC_CASE =
  "a new in-parts registration asks contextIsNew over its creation record and reports no gap";
export const CREATION_CODEC_RUN = "ENVOY_NATIVE_CREATION_CODEC_CASE";

export function registerCreationCodecCase(): void {
  const directory = useNativeClusterDirectory();
  const hostDirectory = temporaryDirectories("native-codec-creation-host");
  const token = TOKEN;
  const sid = "sess-codec-creation";
  const user = { sid, ctx: tokenAnswerContextId(token, sid) };
  const topics = Array.from({ length: 66 }, (_, index) => {
    const prefix = `notifications.${index}.`;
    return prefix + '"'.repeat(SUBJECT_MAX_BYTES - prefix.length);
  });
  const service = catchupService(directory);
  const cluster = nativeCluster(directory, { sessions: [user], catchup: service });
  let origin = 0;
  let session: NativeSession | undefined;
  clusterHooks(cluster, {
    async ready(store) {
      const harness = await store("harness");
      origin = mintingStart(await writeGenerationKey(harness));
    },
    async close() {
      await session?.close();
    },
  });

  test(CREATION_CODEC_CASE, async () => {
    expect(
      Buffer.byteLength(
        encodeCatchup("CatchupRegisterRequest", {
          request_id: "a".repeat(32),
          change: "b".repeat(32),
          scope: token.scope,
          read_only: token.read_only,
          projects: token.projects,
          topics,
        })
      )
    ).toBeGreaterThan(ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES);
    const clock = drivenClock(origin);
    const host = hostStandIn({
      directory: hostDirectory(),
      now: () => clock.now(),
      follows: topics,
    });
    session = await startSession({
      cluster,
      user,
      token,
      clock,
      host,
      periods: nativePeriods({ heartbeatMs: 86_400_000, presenceMs: 86_400_000 }),
    });
    const registration = await until("the in-parts registration committed", () => {
      for (const request of service.requestsOf("register", user)) {
        if (request.answer === undefined) continue;
        try {
          return decodeCatchup("CatchupRegisterResult", request.answer);
        } catch {}
      }
      return undefined;
    });
    const requests = service.requestsOf("register", user);
    const parts = requests.flatMap((request) => {
      if (request.body !== undefined || request.answer === undefined) return [];
      try {
        return [decodeEnvoyContextPartAnswer(request.answer)];
      } catch {
        return [];
      }
    });
    expect(
      parts.some((part) => part.stored > 0 && part.change === registration.commit.change)
    ).toBe(true);
    const challenged = requests.find((request) => {
      const manifest = request.body as Partial<EnvoyContextManifest> | undefined;
      return (
        manifest?.kind === "registration" &&
        (manifest.parts ?? 0) > 0 &&
        manifest.acknowledges === undefined &&
        request.answer !== undefined
      );
    });
    const challenge = decodeEnvoyContextChallenge(challenged?.answer ?? "");
    expect(challenge?.challenge).toMatchObject({
      reason: "unknown",
      state: createHash("sha256")
        .update(encodeCatchup("CatchupContextCreation", { create: true }))
        .digest("hex"),
    });
    expect(challenge?.generation_seen).toBeDefined();
    expect(
      host.events().filter((event) => event.item === "context" && event.step === "answered")
    ).toEqual([expect.objectContaining({ outcome: "new" })]);
    expect(
      host.events().filter((event) => event.item === "context" && event.step === "called")
    ).toEqual([expect.objectContaining({ generationSeen: challenge?.generation_seen })]);
    expect(
      requests.find(
        (request) =>
          (request.body as Partial<EnvoyContextManifest> | undefined)?.change ===
          registration.commit.change
      )?.body
    ).toMatchObject({ kind: "registration", parts: 1, acknowledges: challenge.challenge });
    expect(host.reports()).toEqual([]);
    expect(registration.commit.registration_seq).toBeGreaterThan(0);
  });
}
