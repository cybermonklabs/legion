# Test the remedy a refusal gives

When a check or an API refusal tells an author what to write instead, test that input through the check or API and require it to pass.
Keep a prohibited input beside it and require that input to fail.
For the daemon API contract checks, a fragment that names a contract entry by its 14-digit id must pass, while a fragment that names an unreleased contract number must fail.
An assertion on the refusal's wording proves neither.
