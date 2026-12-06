# Captured GitHub repository reads

These responses were captured on 2026-12-06 at 08:23Z with REST API version `2022-11-28`.
The source is `dispatch://INFRA-8102/artifact/github-captures-md@v1` (content SHA-256 `26b6367fed30c19eaab60b88005c62fa8553375e928df454a9579c0843d23541`).
Each file preserves the status, selected response headers and compacted body from that record.
The 200 bodies retain only `id`, `node_id`, `name`, `full_name`, `private`, `html_url` and `url`.
No credential is stored here or needed to replay the responses.

- `own-200.json`: the repository's own name, captured through a review App installation token:

  ```sh
  gh api -i -H 'X-GitHub-Api-Version: 2022-11-28' repos/cybermonklabs/legion
  ```

- `old-name-301.json`: an unauthenticated read of the previous name, redirected to its numeric id:

  ```sh
  curl -sS -i -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' https://api.github.com/repos/sjawhar/legion
  ```

- `redirect-target-200.json`: an unauthenticated read of that redirect's target, whose `full_name` differs from the old name:

  ```sh
  curl -sS -i -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' https://api.github.com/repositories/1146927990
  ```

- `missing-404.json`: an unauthenticated read of a name that does not exist:

  ```sh
  curl -sS -i -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' https://api.github.com/repos/cybermonklabs/no-such-repository-infra-8102
  ```

The tests serve these files from loopback and never repeat the capture commands.
Rate limits and server failures use separate synthetic responses because GitHub cannot be asked to produce them on demand.
