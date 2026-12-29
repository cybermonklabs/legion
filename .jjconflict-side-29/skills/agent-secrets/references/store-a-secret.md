# Store a secret

1. **Choose the write form.** `agent-secrets --help` lists one form for creating a secret and one for replacing an existing value.

2. **Use the right identity.** Both forms use the cloud credential supplied by the environment.
   The client prints which identity it uses before its first call to the store. That line does not wait for confirmation.
   If the selected `gcloud` configuration or account would use a person's login, ask that person to run the command.
   Do not run it under that login: the write would run as that person.

3. **Enter the value without saving it in shell history.**
   Type the value at the prompt to keep it out of shell history.

Tags, deletion and restore: https://cybermonklabs.github.io/legion/broker/guides/manage-a-secret/.
