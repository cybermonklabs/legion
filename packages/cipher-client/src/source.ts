// packages/cipher-client/src/source.ts

/** One platform identity read at the moment it is traded: the subject token of the broker's RFC
 *  8693 exchange, and the type the exchange reads it under. */
export interface SubjectToken {
  readonly token: string;
  readonly tokenType: string;
}

/**
 * A platform identity this process can prove, read fresh each time it is asked. The grant issues
 * no refresh token, so every renewal asks its source again — a projected token the kubelet
 * rewrote in place, a metadata token minted anew, a person's identity token renewed at their
 * issuer — and a source that caches must cache for less than the token it answers lives.
 *
 * It mirrors the Go client's `Source` (`packages/envoy/internal/cipherclient/source.go`). The
 * implementations here are a machine's four identities — a pod's projected token
 * (`projected-token.ts`), a Compute Engine machine's own Google identity token
 * (`metadata-identity.ts`), a Google identity token minted through a workload identity pool
 * (`pool-identity.ts`) and a GitHub Actions run's OIDC token (`github-actions-identity.ts`) — a
 * person's sign-in on the machine (`person-identity.ts`), and a machine's device login
 * (`device-login.ts`), which the Go client has no counterpart of.
 */
export interface TokenSource {
  /**
   * The subject token to present and the type it is presented under, or a rejected promise that
   * never reached the broker: an identity this machine could not read is never an empty token for
   * the broker to refuse.
   */
  read(signal?: AbortSignal): Promise<SubjectToken>;
  /** Names the identity in a refusal, without naming the token: the file read, the metadata
   *  server asked, the pool federated at, or the person whose sign-in it is. */
  describe(): string;
  /** The person whose sign-in this is, where it is one: a broker refusal that names a person is
   *  printed only where it names this one (`isKnownBrokerRefusal`). */
  readonly person?: string;
  /**
   * Runs `trade` with the subject token, for a source whose token another process can end while
   * this one still holds it: a device login, whose every refresh revokes the access tokens it
   * answered before (`device-login.ts`). The source holds what keeps other processes from ending
   * the token until `trade` settles, and answers what `trade` answers. A source without it is
   * read (`read`) and its token traded.
   *
   * `leastLifeMs`, where given, is the least life in milliseconds the subject token it presents
   * must still have, for a trade whose token the broker ends no later than its subject's; a source
   * that cannot choose its token ignores it.
   */
  spend?<T>(
    trade: (subject: SubjectToken) => Promise<T>,
    signal?: AbortSignal,
    leastLifeMs?: number
  ): Promise<T>;
  /**
   * Opens, ahead of a trade the token client has scheduled, the connections reading this
   * identity makes, for a source that reads it over the network through `fetch`: Bun's
   * `fetch.preconnect` looks the host's name up and connects, so the read finds the connection
   * open (`WARM_LEAD_MS`, token-client.ts). It returns at once and never throws. A source without
   * it opens nothing ahead.
   */
  warm?(): void;
}
