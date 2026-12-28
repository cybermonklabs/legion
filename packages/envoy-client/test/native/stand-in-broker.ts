import type { TokenAnswer } from "@legion/contracts/envoy-native";
import type { BrokerNatsCredential } from "../../src/nats-credential";

const TOKEN_LIFE_MS = 60 * 60_000;

export class StandInBroker {
  token = 1;
  authority: TokenAnswer | undefined;
  renewals = 0;
  due = Date.now() + TOKEN_LIFE_MS;

  constructor(authority: TokenAnswer | undefined) {
    this.authority = authority;
  }

  credential = (): BrokerNatsCredential => {
    let held = 0;
    let presented = 0;
    let authority: TokenAnswer | undefined;
    const take = async () => {
      held = this.token;
      authority = this.authority;
    };
    return {
      ready: take,
      renew: async () => {
        this.renewals += 1;
        this.due = Date.now() + TOKEN_LIFE_MS;
        await take();
      },
      authenticator: () => {
        presented = held;
        return { auth_token: `token-${held}` };
      },
      authority: () => authority,
      expiresAt: () => new Date(Date.now() + TOKEN_LIFE_MS),
      renewsAt: () => new Date(this.due),
      needsReconnect: () => presented !== held,
      tokenGeneration: () => held,
      tokenSession: () => "s1",
      refused: () => undefined,
      admitted: () => {},
      admissions: () => ({ count: 0, dialedAt: undefined }),
    };
  };
}
