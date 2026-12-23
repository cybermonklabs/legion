// packages/envoy-client/test/unscheduled-retry.ts
//
// The retry tracker of a registration a test makes with no heartbeat to retry on
// (`registrationRetry`): its timer never runs, so a row reads only what the registration itself
// does and tells.

import { type RegistrationRetry, registrationRetry } from "../src/registration-retry";

export function unscheduledRetry(): RegistrationRetry {
  return registrationRetry({ run: () => undefined, schedule: () => undefined });
}
