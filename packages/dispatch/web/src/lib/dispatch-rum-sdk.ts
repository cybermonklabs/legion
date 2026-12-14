// This entry keeps the SDK in a named, optional dashboard chunk, which starts it.
import { datadogRum, type RumInitConfiguration } from "@datadog/browser-rum-slim";

/** Starts the SDK with `configuration`, and answers it. */
export function startRum(configuration: RumInitConfiguration) {
  datadogRum.init(configuration);
  return datadogRum;
}
