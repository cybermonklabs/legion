# The broker_client filter's gate: what job broker-client reads.
PROGRAMS = [
    ("broker_client", "packages/cipher-client",
     "ci-job-broker-client.yaml's broker-client job: Typecheck the broker client"),
]

GATE = gate("broker_client", "broker-client", reads=reads(
    ("packages/cipher-client/**", f"{at('broker-client', 'Typecheck the broker client')} and test in "
                                  "packages/cipher-client; its modules import one another, node:, bun:, the "
                                  "third-party packages its manifest names and @legion/contracts"),
    (CONTRACTS_SRC, "packages/cipher-client/src/token-client.ts imports @legion/contracts/trailing-slash"),
    (TEST_FIXTURES_SRC, "packages/cipher-client/src/__tests__ import @legion/test-fixtures"),
    (f"{ENVOY}/internal/ciphertoken/testdata/connection-proof-go.json", "packages/cipher-client/src/__tests__/dpop.test.ts reads the Go signer's committed connection proof and verifies it with jose"),
    (f"{ENVOY}/internal/ciphertoken/testdata/connection-proof-ts.json", "packages/cipher-client/src/__tests__/dpop.test.ts reads this signer's committed connection proof and holds it to the signer's claim names"),
    (f"{ENVOY}/internal/cipher/oauth/testdata/refusal-descriptions.json", "packages/cipher-client/src/__tests__/refusal-corpus.test.ts reads the broker's refusal texts as its OAuth library writes them, which internal/cipher/oauth's refusal-corpus test writes"),
    (f"{ENVOY}/internal/cipher/oauth/testdata/refusal-codes.json", "packages/cipher-client/src/__tests__/refusal-corpus.test.ts reads the OAuth codes the broker's library writes, which internal/cipher/oauth's refusal-corpus test writes, and holds LIBRARY_OAUTH_ERROR_CODES to them"),
    (f"{ENVOY}/internal/cipherclient/testdata/wire.json", "packages/cipher-client/src/__tests__/wire.test.ts reads the Go package's own corpus by relative path (CORPUS_PATH) - that file itself, never a copy, so the two clients are held to one wire; refusal-corpus.test.ts reads it for the broker's own refusal codes"),
    (f"{ENVOY}/internal/cipherclient/testdata/renewal.json", "packages/cipher-client/src/__tests__/renewal.test.ts reads the Go package's renewal corpus by relative path (RENEWAL_CORPUS), which cipherclient's renewal test replays too, so both clients renew at the moment it names"),
    (f"{ENVOY}/internal/cipherclient/testdata/github-actions-token.json", "packages/cipher-client/src/__tests__/github-actions-identity.test.ts reads GitHub's answers as a real run captured them by relative path (FIXTURE) and serves them from its stub GitHub; the Go client's githubactions_test.go reads the same file"),
    (f"{ENVOY}/internal/cipherclient/testdata/machine-identities.json", "packages/cipher-client/src/__tests__/machine-identities.test.ts reads the one list of machine identities by relative path (CORPUS) and holds machineIdentity to it, as the Go suite's machine_identities_test.go holds the Go client to the same file"),
    (f"{ENVOY}/internal/cipher/api/testdata/unreadable-key-set-answers.json", "packages/cipher-client/src/__tests__/stub.ts reads the broker's answers through an unreadable key set by relative path (keySetOutage), which internal/cipher/api's TestTheUnreadableKeySetAnswersAreTheFixture writes from the broker's real server; the retry-loop, renewal and proxy-placeholder rows replay it"),
) + dispatch_api_types(at("broker-client", "Typecheck the broker client")) + bun_job("broker-client")
  + bun_test_run("broker-client", "Test the broker client"))
