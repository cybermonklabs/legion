# Test the remedy a refusal gives

When a check or an API refusal tells an author what to write instead, test that input through the check or API and require it to pass.
Keep a prohibited input beside it and require that input to fail.
For the config check, a `legion.yaml` with the key the refusal names must pass, while the file with the refused key must fail.
An assertion on the refusal's wording proves neither.
