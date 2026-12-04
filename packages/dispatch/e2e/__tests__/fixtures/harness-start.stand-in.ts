import type { startHarness as realStartHarness } from "../../harness-start";

export const startHarness: typeof realStartHarness = async () => {
  const dispatch = process.env.PREFLIGHT_DISPATCH_PORT;
  const fakeEnvoy = process.env.PREFLIGHT_FAKE_ENVOY_PORT;
  if (!dispatch || !fakeEnvoy) throw new Error("the preflight responder ports were not passed in");
  const firstExit = Promise.withResolvers<never>().promise;
  return {
    env: { DISPATCH_E2E_PORT: dispatch, FAKE_ENVOY_PORT: fakeEnvoy },
    processes: [],
    firstExit: () => firstExit,
    // The parent test owns both responders.
    stop: () => Promise.resolve(),
  };
};
