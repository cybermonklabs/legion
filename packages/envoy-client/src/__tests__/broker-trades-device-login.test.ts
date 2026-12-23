import { expect, test } from "bun:test";
import { brokerTradesDeviceLogin } from "../broker-credential";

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
