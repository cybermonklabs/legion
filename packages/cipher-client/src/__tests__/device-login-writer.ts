import { DeviceLoginIdentity } from "../device-login";

const path = process.env.TEST_DEVICE_LOGIN_WRITE_PATH;
const brokerUrl = process.env.TEST_DEVICE_LOGIN_WRITE_BROKER;
if (path === undefined || brokerUrl === undefined) process.exit(2);

const identity = new DeviceLoginIdentity({ path, brokerUrl });
console.log("ready");
try {
  const subject = await identity.read(AbortSignal.timeout(10_000));
  if (subject.token !== "fixture-access-second") process.exit(1);
} catch {
  process.exit(1);
}
