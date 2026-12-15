# release-push test fixtures

`meta-ssh-keys.json` is GitHub's published SSH host keys, the `ssh_keys` field of
`GET /meta`, captured on 2026-12-15 with:

```sh
gh api meta --jq '{ssh_keys}' | python3 -m json.tool --indent 2
```

`release-push.test.sh` holds the host keys `release-push.sh` pins (`github_known_hosts`) to
this answer, so the test reads no network. When GitHub rotates a host key, capture the
answer again and change the pinned keys in the same change.
