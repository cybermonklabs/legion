import { expect, test } from "bun:test";
import { brokerTradesDeviceLogin } from "../broker-credential";

// The answer cipher-client's factory reads to pick a device login's client (`brokerTokenClient`):
// claude-envoy's hooks leave every read whose trade spends the device login to a process of its
// own, so a wrong `false` here would put that trade back in a process its host can kill.
test("a broker credential trades the device login only where the machine's identity is one", () => {
  const broker = "http://127.0.0.1:1";
  expect(
    brokerTradesDeviceLogin({
      AGENT_SECRETS_URL: broker,
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      AGENT_SECRETS_DEVICE_LOGIN_FILE: "/nowhere/device-login.json",
    })
  ).toBe(true);
  expect(
    brokerTradesDeviceLogin({
      AGENT_SECRETS_URL: broker,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: "/nowhere/token",
    })
  ).toBe(false);
  expect(brokerTradesDeviceLogin({ AGENT_SECRETS_URL: broker })).toBe(false);
});
