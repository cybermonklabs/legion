## Contract change census

Fill this in when the change adds a refusal, makes a field required, removes or renames a field, or changes a signature at a process or package boundary (docs/contracts.md); otherwise write "No contract changes".

- Register entries changed (contracts/register/):
- The search commands run at this head, and the hits of each:
- Each hit, with its disposition: the readers and writers of those entries, from each entry's `readers` and `writers`, and how each keeps working:
- Rollout (choose one):
  - Warn-first.
  - An immediate refusal naming the vulnerability it closes.
  - A package API cutover where every caller is in the same Go module or web bundle.
    This pull request updates the API and every caller, with no shim.
