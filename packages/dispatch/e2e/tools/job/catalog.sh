# shellcheck shell=bash
# catalog.sh, sourced, defines catalog: `catalog <program> [jq args]`, `catalog index [jq args]`
# and `catalog template <name>` read agent-infra's catalog, as
# skill://running-heavy-jobs/references/catalog.md defines it, from the repository
# AGENT_INFRA_CATALOG_REPO names (owner/name, required) at AGENT_INFRA_CATALOG_REF (default main).
# Needs jq, and gh or agent-secrets with curl.
catalog() {
  local ref=${AGENT_INFRA_CATALOG_REF:-main} repo=${AGENT_INFRA_CATALOG_REPO:-} index path body
  local -a fetch
  [ -n "$repo" ] || { echo "catalog: set AGENT_INFRA_CATALOG_REPO to agent-infra's repository, as owner/name" >&2; return 2; }
  if gh auth status >/dev/null 2>&1; then
    fetch=(sh -c 'gh api "repos/$1/contents/$2?ref=$3" -H "Accept: application/vnd.github.raw"' sh "$repo")
  else
    fetch=(agent-secrets GITHUB_READ --target "$repo" --reason "catalog: read agent-infra's catalog at ref $ref for a Dispatch browser build Job" -- sh -c 'printf "Authorization: Bearer %s" "$GITHUB_READ" |
      curl -fsS -H @- -H "Accept: application/vnd.github.raw" "https://api.github.com/repos/$1/contents/$2?ref=$3"' sh "$repo")
  fi
  index=$("${fetch[@]}" catalog/index.json "$ref") || return
  case ${1-} in
    index)
      shift
      jq "$@" <<<"$index"
      ;;
    template)
      path=$(jq -er --arg n "${2-}" '.templates[$n].file // error("the catalog index names no template \($n)")' <<<"$index") || return
      body=$("${fetch[@]}" "$path" "$ref") || return
      printf '%s\n' "$body"
      ;;
    *)
      path=$(jq -er --arg p "${1-}" '.programs[$p].file // error("the catalog index names no program \($p)")' <<<"$index") || return
      shift
      body=$("${fetch[@]}" "$path" "$ref") || return
      jq "$@" <<<"$body"
      ;;
  esac
}
