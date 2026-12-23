import { type RegistrationRetry, registrationRetry } from "../src/registration-retry";

export function unscheduledRetry(): RegistrationRetry {
  return registrationRetry({ run: () => undefined, schedule: () => undefined });
}
