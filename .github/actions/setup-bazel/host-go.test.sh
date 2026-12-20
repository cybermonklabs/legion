#!/usr/bin/env bash
# Exercise setup-bazel's host go (host-go.sh) with a stand-in bazel and a stand-in Go SDK under a
# stand-in output base, and the Go version the jobs' cache keys read (go-version.sh). The
# repository maps are the ones Bazel printed for this repository. The SDK that rules_go's
# go_host_compatible_sdk_label names exists only once the stand-in fetched it, and becomes the host
# go: GOTOOLCHAIN=local, GOROOT as its repository's path under the output base (also where that
# path is a link into a repository contents cache), and its bin and the GOPATH bin on PATH. A map
# printed with spaces and line breaks reads the same. Every Bazel command is a `mod`, `fetch` or
# `info`, which analyse no target, with no startup option of its own. Each broken copy fails naming
# what it found: a repository map that fails or names no repository it should, a fetch or an info
# that fails, a missing defs.bzl or one that names no SDK, a missing SDK, a go of another version, a
# go env GOROOT or GOPATH that fails, a GOROOT whose go is another one, and a go.work with no
# version or one with no patch number.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
host_go="$script_dir/host-go.sh"
go_version="$script_dir/go-version.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh disable=SC1091
source "$script_dir/../../scripts/test-lib.sh"

RULES_GO=rules_go+
LABEL_REPO=rules_go++go_sdk+go_host_compatible_sdk_label
SDK_NAME=main___download_0_linux_amd64
SDK_REPO=rules_go++go_sdk+main___download_0_linux_amd64

# A stand-in bazel. It records each call, all its words, and whether the OIDC request reached it.
# `mod ... dump_repo_mapping <repo>` prints the map that $STUB_MAP_<n> holds for the main
# repository (n=main), rules_go (n=rules_go) and the label repository (n=label), or fails where
# $STUB_MAP_FAIL names that n. `fetch --repo=@@<repo>` writes the label repository's defs.bzl
# ($STUB_DEFS; none where $STUB_DEFS is the word none), or moves the SDK that sdk() staged under
# $STUB_OUTPUT_BASE/staged into external/ (behind a link from a contents cache directory where
# $STUB_CONTENTS_CACHE is set), and fails where $STUB_FETCH_FAIL names <repo>. `info output_base`
# prints $STUB_OUTPUT_BASE and exits $STUB_INFO_STATUS.
mkdir -p "$work/bin"
cat > "$work/bin/bazel" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STUB_CALLS"
printf 'oidc=%s\n' "${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-unset}" >> "$STUB_CALLS"
while [ $# -gt 0 ] && [[ $1 == --* ]]; do shift; done
command=${1:-}
shift || true
case "$command" in
  mod)
    repo=${*: -1}
    case "$repo" in
      '') n=main ;;
      rules_go+) n=rules_go ;;
      rules_go++go_sdk+go_host_compatible_sdk_label) n=label ;;
      *) echo "stand-in bazel: no map for '$repo'" >&2; exit 2 ;;
    esac
    [ "${STUB_MAP_FAIL:-}" != "$n" ] || { echo "ERROR: stand-in mod fails for $n" >&2; exit 2; }
    var="STUB_MAP_$n"
    printf '%s\n' "${!var}"
    ;;
  fetch)
    repo=
    for argument; do [[ $argument == --repo=@@* ]] && repo=${argument#--repo=@@}; done
    [ "${STUB_FETCH_FAIL:-}" != "$repo" ] || { echo "ERROR: stand-in fetch fails for $repo" >&2; exit 1; }
    if [ "$repo" = rules_go++go_sdk+go_host_compatible_sdk_label ] && [ "$STUB_DEFS" != none ]; then
      mkdir -p "$STUB_OUTPUT_BASE/external/$repo"
      printf '%s\n' "$STUB_DEFS" > "$STUB_OUTPUT_BASE/external/$repo/defs.bzl"
    elif [ -d "$STUB_OUTPUT_BASE/staged/$repo" ]; then
      mkdir -p "$STUB_OUTPUT_BASE/external"
      if [ -n "${STUB_CONTENTS_CACHE:-}" ]; then
        mkdir -p "$STUB_CONTENTS_CACHE"
        mv "$STUB_OUTPUT_BASE/staged/$repo" "$STUB_CONTENTS_CACHE/entry"
        ln -s "$STUB_CONTENTS_CACHE/entry" "$STUB_OUTPUT_BASE/external/$repo"
      else
        mv "$STUB_OUTPUT_BASE/staged/$repo" "$STUB_OUTPUT_BASE/external/$repo"
      fi
    fi
    ;;
  info)
    printf '%s\n' "$STUB_OUTPUT_BASE"
    exit "${STUB_INFO_STATUS:-0}"
    ;;
  *)
    echo "stand-in bazel: unexpected command $command" >&2
    exit 2
    ;;
esac
SH
chmod +x "$work/bin/bazel"

# sdk <base> <GOVERSION> [GOROOT]: stage a stand-in Go SDK under <base>/staged/$SDK_REPO, which
# the stand-in bazel's fetch moves to <base>/external/$SDK_REPO. Its go answers go env; its GOROOT
# is the resolved directory of its own executable, as a real go's is, unless [GOROOT] names another.
# Its `go env <name>` fails where $STUB_GO_FAIL is <name>.
sdk() {
  local base=$1 version=$2 root=${3:-}
  local go="$base/staged/$SDK_REPO/bin/go" answer
  mkdir -p "${go%/*}"
  # shellcheck disable=SC2016 # the generated go expands $self when it runs
  answer='echo "${self%/bin/go}"'
  [ -z "$root" ] || answer="echo '$root'"
  cat > "$go" <<SH
#!/usr/bin/env bash
[ "\${GOTOOLCHAIN:-}" = local ] || { echo "stand-in go: GOTOOLCHAIN is '\${GOTOOLCHAIN:-}', not local" >&2; exit 3; }
[ "\$1" != env ] || [ "\$2" != "\${STUB_GO_FAIL:-}" ] || { echo "stand-in go: env \$2 fails" >&2; exit 1; }
self=\$(readlink -f "\$0")
case "\$1 \$2" in
  "env GOVERSION") echo "$version" ;;
  "env GOROOT") $answer ;;
  "env GOPATH") echo "$base/gopath" ;;
  *) echo "stand-in go: unexpected \$*" >&2; exit 2 ;;
esac
SH
  chmod +x "$go"
}

MAP_MAIN='{"ci_busybox":"rules_oci++oci+ci_busybox","ci_busybox_linux_amd64":"rules_oci++oci+ci_busybox_linux_amd64","ci_busybox_linux_arm64_v8":"rules_oci++oci+ci_busybox_linux_arm64_v8","ci_clickhouse_server":"rules_oci++oci+ci_clickhouse_server","ci_clickhouse_server_linux_amd64":"rules_oci++oci+ci_clickhouse_server_linux_amd64","ci_clickhouse_server_linux_arm64":"rules_oci++oci+ci_clickhouse_server_linux_arm64","ci_nats_2_10":"rules_oci++oci+ci_nats_2_10","ci_nats_2_10_linux_amd64":"rules_oci++oci+ci_nats_2_10_linux_amd64","ci_nats_2_10_linux_arm64_v8":"rules_oci++oci+ci_nats_2_10_linux_arm64_v8","ci_nats_2_15_4_alpine":"rules_oci++oci+ci_nats_2_15_4_alpine","ci_nats_2_15_4_alpine_linux_amd64":"rules_oci++oci+ci_nats_2_15_4_alpine_linux_amd64","ci_nats_2_15_4_alpine_linux_arm64_v8":"rules_oci++oci+ci_nats_2_15_4_alpine_linux_arm64_v8","ci_pgvector_textsearch":"rules_oci++oci+ci_pgvector_textsearch","ci_pgvector_textsearch_linux_amd64":"rules_oci++oci+ci_pgvector_textsearch_linux_amd64","ci_pgvector_textsearch_linux_arm64":"rules_oci++oci+ci_pgvector_textsearch_linux_arm64","ci_redpanda_connect":"rules_oci++oci+ci_redpanda_connect","ci_redpanda_connect_linux_amd64":"rules_oci++oci+ci_redpanda_connect_linux_amd64","ci_redpanda_connect_linux_arm64":"rules_oci++oci+ci_redpanda_connect_linux_arm64","nats_server_linux_amd64":"+_repo_rules+nats_server_linux_amd64","nats_server_linux_arm64":"+_repo_rules+nats_server_linux_arm64","nats_server_2_10_29_linux_amd64":"+_repo_rules+nats_server_2_10_29_linux_amd64","nats_server_2_10_29_linux_arm64":"+_repo_rules+nats_server_2_10_29_linux_arm64","jj_linux_amd64":"+_repo_rules+jj_linux_amd64","jj_linux_arm64":"+_repo_rules+jj_linux_arm64","watchman_linux_amd64":"+_repo_rules+watchman_linux_amd64","watchman_linux_arm64":"+_repo_rules+watchman_linux_arm64","changie_linux_amd64":"+_repo_rules+changie_linux_amd64","changie_linux_arm64":"+_repo_rules+changie_linux_arm64","helm_linux_amd64":"+_repo_rules+helm_linux_amd64","helm_linux_arm64":"+_repo_rules+helm_linux_arm64","pulumi_cli_linux_amd64":"+_repo_rules+pulumi_cli_linux_amd64","pulumi_cli_linux_arm64":"+_repo_rules+pulumi_cli_linux_arm64","shellcheck_linux_amd64":"+_repo_rules+shellcheck_linux_amd64","shellcheck_linux_arm64":"+_repo_rules+shellcheck_linux_arm64","actionlint_linux_amd64":"+_repo_rules+actionlint_linux_amd64","actionlint_linux_arm64":"+_repo_rules+actionlint_linux_arm64","squawk_linux_amd64":"+_repo_rules+squawk_linux_amd64","squawk_linux_arm64":"+_repo_rules+squawk_linux_arm64","jq_linux_amd64":"+_repo_rules+jq_linux_amd64","jq_linux_arm64":"+_repo_rules+jq_linux_arm64","quint_linux_amd64":"+_repo_rules+quint_linux_amd64","quint_linux_arm64":"+_repo_rules+quint_linux_arm64","quint_evaluator_linux_amd64":"+_repo_rules+quint_evaluator_linux_amd64","quint_evaluator_linux_arm64":"+_repo_rules+quint_evaluator_linux_arm64","docker_compose_2_12_2_linux_amd64":"+_repo_rules+docker_compose_2_12_2_linux_amd64","docker_compose_2_12_2_linux_arm64":"+_repo_rules+docker_compose_2_12_2_linux_arm64","bazel_linux_amd64":"+_repo_rules+bazel_linux_amd64","bazel_linux_arm64":"+_repo_rules+bazel_linux_arm64","bazelisk_linux_amd64":"+_repo_rules+bazelisk_linux_amd64","bazelisk_linux_arm64":"+_repo_rules+bazelisk_linux_arm64","crane_linux_amd64":"+_repo_rules+crane_linux_amd64","crane_linux_arm64":"+_repo_rules+crane_linux_arm64","uv_linux_amd64":"+_repo_rules+uv_linux_amd64","lean_linux_amd64":"+_repo_rules+lean_linux_amd64","lean_linux_arm64":"+_repo_rules+lean_linux_arm64","pyyaml":"+_repo_rules+pyyaml","omp_linux_amd64":"+_repo_rules2+omp_linux_amd64","claude_code_linux_amd64":"+_repo_rules3+claude_code_linux_amd64","claude_code_linux_arm64":"+_repo_rules3+claude_code_linux_arm64","codex_linux_amd64":"+_repo_rules3+codex_linux_amd64","codex_linux_arm64":"+_repo_rules3+codex_linux_arm64","go_module_proxy":"+_repo_rules4+go_module_proxy","go_module_proxy_served":"+_repo_rules4+go_module_proxy_served","go_module_proxy_go_licenses":"+_repo_rules4+go_module_proxy_go_licenses","downloader_config_registry":"+_repo_rules5+downloader_config_registry","com_authelia_provider_oauth2":"gazelle++go_deps+com_authelia_provider_oauth2","com_github_1password_onepassword_sdk_go":"gazelle++go_deps+com_github_1password_onepassword_sdk_go","com_github_anthropics_anthropic_sdk_go":"gazelle++go_deps+com_github_anthropics_anthropic_sdk_go","com_github_aws_aws_sdk_go_v2":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2","com_github_aws_aws_sdk_go_v2_config":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_config","com_github_aws_aws_sdk_go_v2_credentials":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_credentials","com_github_aws_aws_sdk_go_v2_feature_rds_auth":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_feature_rds_auth","com_github_aws_aws_sdk_go_v2_service_bedrockruntime":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_bedrockruntime","com_github_aws_aws_sdk_go_v2_service_cognitoidentityprovider":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_cognitoidentityprovider","com_github_aws_aws_sdk_go_v2_service_kms":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_kms","com_github_aws_aws_sdk_go_v2_service_s3":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_s3","com_github_aws_aws_sdk_go_v2_service_secretsmanager":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_secretsmanager","com_github_aws_aws_sdk_go_v2_service_sso":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_sso","com_github_aws_aws_sdk_go_v2_service_ssooidc":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_ssooidc","com_github_aws_aws_sdk_go_v2_service_sts":"gazelle++go_deps+com_github_aws_aws_sdk_go_v2_service_sts","com_github_aws_smithy_go":"gazelle++go_deps+com_github_aws_smithy_go","com_github_bazelbuild_buildtools":"gazelle++go_deps+com_github_bazelbuild_buildtools","com_github_blang_semver":"gazelle++go_deps+com_github_blang_semver","com_github_coreos_go_oidc_v3":"gazelle++go_deps+com_github_coreos_go_oidc_v3","com_github_docker_docker":"gazelle++go_deps+com_github_docker_docker","com_github_docker_go_connections":"gazelle++go_deps+com_github_docker_go_connections","com_github_go_jose_go_jose_v4":"gazelle++go_deps+com_github_go_jose_go_jose_v4","com_github_go_logr_logr":"gazelle++go_deps+com_github_go_logr_logr","com_github_go_logr_stdr":"gazelle++go_deps+com_github_go_logr_stdr","com_github_google_go_github_v93":"gazelle++go_deps+com_github_google_go_github_v93","com_github_google_pprof":"gazelle++go_deps+com_github_google_pprof","com_github_google_uuid":"gazelle++go_deps+com_github_google_uuid","com_github_googleapis_enterprise_certificate_proxy":"gazelle++go_deps+com_github_googleapis_enterprise_certificate_proxy","com_github_googleapis_gax_go_v2":"gazelle++go_deps+com_github_googleapis_gax_go_v2","com_github_gorilla_websocket":"gazelle++go_deps+com_github_gorilla_websocket","com_github_grafana_ai_sdk":"gazelle++go_deps+com_github_grafana_ai_sdk","com_github_grafana_ai_sdk_providers_anthropic":"gazelle++go_deps+com_github_grafana_ai_sdk_providers_anthropic","com_github_grafana_ai_sdk_providers_azure":"gazelle++go_deps+com_github_grafana_ai_sdk_providers_azure","com_github_grafana_ai_sdk_providers_openai":"gazelle++go_deps+com_github_grafana_ai_sdk_providers_openai","com_github_grafana_ai_sdk_providers_openai_compatible":"gazelle++go_deps+com_github_grafana_ai_sdk_providers_openai_compatible","com_github_jackc_pgservicefile":"gazelle++go_deps+com_github_jackc_pgservicefile","com_github_jackc_pgx_v5":"gazelle++go_deps+com_github_jackc_pgx_v5","com_github_jackc_puddle_v2":"gazelle++go_deps+com_github_jackc_puddle_v2","com_github_klauspost_compress":"gazelle++go_deps+com_github_klauspost_compress","com_github_nats_io_jwt_v2":"gazelle++go_deps+com_github_nats_io_jwt_v2","com_github_nats_io_nats_go":"gazelle++go_deps+com_github_nats_io_nats_go","com_github_nats_io_nats_server_v2":"gazelle++go_deps+com_github_nats_io_nats_server_v2","com_github_nats_io_nkeys":"gazelle++go_deps+com_github_nats_io_nkeys","com_github_nats_io_nuid":"gazelle++go_deps+com_github_nats_io_nuid","com_github_openai_openai_go_v3":"gazelle++go_deps+com_github_openai_openai_go_v3","com_github_pganalyze_pg_query_go_v6":"gazelle++go_deps+com_github_pganalyze_pg_query_go_v6","com_github_pires_go_proxyproto":"gazelle++go_deps+com_github_pires_go_proxyproto","com_github_pmezard_go_difflib":"gazelle++go_deps+com_github_pmezard_go_difflib","com_github_pulumi_pulumi_aws_sdk_v7":"gazelle++go_deps+com_github_pulumi_pulumi_aws_sdk_v7","com_github_pulumi_pulumi_command_sdk":"gazelle++go_deps+com_github_pulumi_pulumi_command_sdk","com_github_pulumi_pulumi_docker_sdk_v5":"gazelle++go_deps+com_github_pulumi_pulumi_docker_sdk_v5","com_github_pulumi_pulumi_gcp_sdk_v10":"gazelle++go_deps+com_github_pulumi_pulumi_gcp_sdk_v10","com_github_pulumi_pulumi_go_provider":"gazelle++go_deps+com_github_pulumi_pulumi_go_provider","com_github_pulumi_pulumi_kubernetes_sdk_v4":"gazelle++go_deps+com_github_pulumi_pulumi_kubernetes_sdk_v4","com_github_pulumi_pulumi_random_sdk_v4":"gazelle++go_deps+com_github_pulumi_pulumi_random_sdk_v4","com_github_pulumi_pulumi_sdk_v3":"gazelle++go_deps+com_github_pulumi_pulumi_sdk_v3","com_github_pulumi_pulumi_tailscale_sdk":"gazelle++go_deps+com_github_pulumi_pulumi_tailscale_sdk","com_github_reearth_ygo":"gazelle++go_deps+com_github_reearth_ygo","com_github_santhosh_tekuri_jsonschema_v6":"gazelle++go_deps+com_github_santhosh_tekuri_jsonschema_v6","com_github_spf13_cobra":"gazelle++go_deps+com_github_spf13_cobra","com_github_spf13_pflag":"gazelle++go_deps+com_github_spf13_pflag","com_github_spf13_viper":"gazelle++go_deps+com_github_spf13_viper","com_github_stretchr_testify":"gazelle++go_deps+com_github_stretchr_testify","com_github_swaggest_jsonschema_go":"gazelle++go_deps+com_github_swaggest_jsonschema_go","com_github_swaggest_openapi_go":"gazelle++go_deps+com_github_swaggest_openapi_go","com_github_testcontainers_testcontainers_go":"gazelle++go_deps+com_github_testcontainers_testcontainers_go","com_github_testcontainers_testcontainers_go_modules_nats":"gazelle++go_deps+com_github_testcontainers_testcontainers_go_modules_nats","com_github_wasilibs_go_pgquery":"gazelle++go_deps+com_github_wasilibs_go_pgquery","com_github_yuin_goldmark":"gazelle++go_deps+com_github_yuin_goldmark","com_github_zricethezav_gitleaks_v8":"gazelle++go_deps+com_github_zricethezav_gitleaks_v8","com_google_cloud_go_auth":"gazelle++go_deps+com_google_cloud_go_auth","com_google_cloud_go_auth_oauth2adapt":"gazelle++go_deps+com_google_cloud_go_auth_oauth2adapt","com_google_cloud_go_cloudsqlconn":"gazelle++go_deps+com_google_cloud_go_cloudsqlconn","com_google_cloud_go_compute_metadata":"gazelle++go_deps+com_google_cloud_go_compute_metadata","com_google_cloud_go_iam":"gazelle++go_deps+com_google_cloud_go_iam","com_google_cloud_go_kms":"gazelle++go_deps+com_google_cloud_go_kms","com_google_cloud_go_secretmanager":"gazelle++go_deps+com_google_cloud_go_secretmanager","com_google_cloud_go_storage":"gazelle++go_deps+com_google_cloud_go_storage","in_gopkg_evanphx_json_patch_v4":"gazelle++go_deps+in_gopkg_evanphx_json_patch_v4","in_gopkg_yaml_v3":"gazelle++go_deps+in_gopkg_yaml_v3","io_k8s_api":"gazelle++go_deps+io_k8s_api","io_k8s_apimachinery":"gazelle++go_deps+io_k8s_apimachinery","io_k8s_client_go":"gazelle++go_deps+io_k8s_client_go","io_opentelemetry_go_otel":"gazelle++go_deps+io_opentelemetry_go_otel","org_golang_google_api":"gazelle++go_deps+org_golang_google_api","org_golang_google_grpc":"gazelle++go_deps+org_golang_google_grpc","org_golang_google_protobuf":"gazelle++go_deps+org_golang_google_protobuf","org_golang_x_crypto":"gazelle++go_deps+org_golang_x_crypto","org_golang_x_exp":"gazelle++go_deps+org_golang_x_exp","org_golang_x_net":"gazelle++go_deps+org_golang_x_net","org_golang_x_oauth2":"gazelle++go_deps+org_golang_x_oauth2","org_golang_x_sync":"gazelle++go_deps+org_golang_x_sync","org_golang_x_sys":"gazelle++go_deps+org_golang_x_sys","org_golang_x_term":"gazelle++go_deps+org_golang_x_term","org_golang_x_text":"gazelle++go_deps+org_golang_x_text","org_golang_x_time":"gazelle++go_deps+org_golang_x_time","org_golang_x_tools":"gazelle++go_deps+org_golang_x_tools","bun":"+_repo_rules6+bun","bun_deps":"+_repo_rules7+bun_deps","codegraph_plugin_deps":"+_repo_rules7+codegraph_plugin_deps","codegraph_cli_deps":"+_repo_rules7+codegraph_cli_deps","pgbouncer_aarch64":"+postgres+pgbouncer_aarch64","pgbouncer_x86_64":"+postgres+pgbouncer_x86_64","postgresql16_aarch64":"+postgres+postgresql16_aarch64","postgresql16_x86_64":"+postgres+postgresql16_x86_64","postgresql_aarch64":"+postgres+postgresql_aarch64","postgresql_x86_64":"+postgres+postgresql_x86_64","seaweedfs_linux_amd64":"+_repo_rules8+seaweedfs_linux_amd64","seaweedfs_linux_arm64":"+_repo_rules8+seaweedfs_linux_arm64","legion_served_36267ca7":"+_repo_rules8+legion_served_36267ca7","playwright_chromium_linux_amd64":"+_repo_rules9+playwright_chromium_linux_amd64","bun_checkout":"+_repo_rules10+bun_checkout","postgresql":"+_repo_rules11+postgresql","tmux":"+_repo_rules11+tmux","dispatch_clone_base":"+_repo_rules12+dispatch_clone_base","dispatch_migrations_base":"+_repo_rules12+dispatch_migrations_base","dispatch_readme_revisions":"+_repo_rules13+dispatch_readme_revisions","":"","legion":"","bazel_skylib":"bazel_skylib+","platforms":"platforms","rules_shell":"rules_shell+","rules_go":"rules_go+","gazelle":"gazelle+","rules_itest":"rules_itest+","rules_oci":"rules_oci+","bazel_tools":"bazel_tools","local_config_platform":"local_config_platform"}'
MAP_RULES_GO='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk","go_host_compatible_sdk_label":"rules_go++go_sdk+go_host_compatible_sdk_label","go_toolchains":"rules_go++go_sdk+go_toolchains","io_bazel_rules_nogo":"rules_go++go_sdk+io_bazel_rules_nogo","com_github_aymanbagabas_go_udiff":"gazelle++go_deps+com_github_aymanbagabas_go_udiff","com_github_gogo_protobuf":"gazelle++go_deps+com_github_gogo_protobuf","com_github_golang_mock":"gazelle++go_deps+com_github_golang_mock","com_github_golang_protobuf":"gazelle++go_deps+com_github_golang_protobuf","org_golang_google_genproto":"gazelle++go_deps+org_golang_google_genproto","org_golang_google_grpc":"gazelle++go_deps+org_golang_google_grpc","org_golang_google_grpc_cmd_protoc_gen_go_grpc":"gazelle++go_deps+org_golang_google_grpc_cmd_protoc_gen_go_grpc","org_golang_google_protobuf":"gazelle++go_deps+org_golang_google_protobuf","org_golang_x_mod":"gazelle++go_deps+org_golang_x_mod","org_golang_x_net":"gazelle++go_deps+org_golang_x_net","org_golang_x_sync":"gazelle++go_deps+org_golang_x_sync","org_golang_x_sys":"gazelle++go_deps+org_golang_x_sys","org_golang_x_text":"gazelle++go_deps+org_golang_x_text","org_golang_x_tools":"gazelle++go_deps+org_golang_x_tools","bazel_gazelle_go_repository_config":"gazelle++go_deps+bazel_gazelle_go_repository_config","org_golang_google_genproto_googleapis_bytestream":"gazelle++go_deps+org_golang_google_genproto_googleapis_bytestream","org_golang_google_genproto_googleapis_rpc":"gazelle++go_deps+org_golang_google_genproto_googleapis_rpc","org_golang_x_crypto":"gazelle++go_deps+org_golang_x_crypto","io_bazel_rules_go":"rules_go+","io_bazel_rules_go_bazel_features":"bazel_features+","bazel_skylib":"bazel_skylib+","platforms":"platforms","rules_proto":"rules_proto+","com_google_protobuf":"protobuf+","rules_shell":"rules_shell+","rules_cc":"rules_cc+","package_metadata":"package_metadata+","gazelle":"gazelle+","bazel_tools":"bazel_tools","local_config_platform":"local_config_platform"}'
MAP_LABEL='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk","go_host_compatible_sdk_label":"rules_go++go_sdk+go_host_compatible_sdk_label","go_toolchains":"rules_go++go_sdk+go_toolchains","io_bazel_rules_nogo":"rules_go++go_sdk+io_bazel_rules_nogo","com_github_aymanbagabas_go_udiff":"gazelle++go_deps+com_github_aymanbagabas_go_udiff","com_github_gogo_protobuf":"gazelle++go_deps+com_github_gogo_protobuf","com_github_golang_mock":"gazelle++go_deps+com_github_golang_mock","com_github_golang_protobuf":"gazelle++go_deps+com_github_golang_protobuf","org_golang_google_genproto":"gazelle++go_deps+org_golang_google_genproto","org_golang_google_grpc":"gazelle++go_deps+org_golang_google_grpc","org_golang_google_grpc_cmd_protoc_gen_go_grpc":"gazelle++go_deps+org_golang_google_grpc_cmd_protoc_gen_go_grpc","org_golang_google_protobuf":"gazelle++go_deps+org_golang_google_protobuf","org_golang_x_mod":"gazelle++go_deps+org_golang_x_mod","org_golang_x_net":"gazelle++go_deps+org_golang_x_net","org_golang_x_sync":"gazelle++go_deps+org_golang_x_sync","org_golang_x_sys":"gazelle++go_deps+org_golang_x_sys","org_golang_x_text":"gazelle++go_deps+org_golang_x_text","org_golang_x_tools":"gazelle++go_deps+org_golang_x_tools","bazel_gazelle_go_repository_config":"gazelle++go_deps+bazel_gazelle_go_repository_config","org_golang_google_genproto_googleapis_bytestream":"gazelle++go_deps+org_golang_google_genproto_googleapis_bytestream","org_golang_google_genproto_googleapis_rpc":"gazelle++go_deps+org_golang_google_genproto_googleapis_rpc","org_golang_x_crypto":"gazelle++go_deps+org_golang_x_crypto","io_bazel_rules_go":"rules_go+","io_bazel_rules_go_bazel_features":"bazel_features+","bazel_skylib":"bazel_skylib+","platforms":"platforms","rules_proto":"rules_proto+","com_google_protobuf":"protobuf+","rules_shell":"rules_shell+","rules_cc":"rules_cc+","package_metadata":"package_metadata+","gazelle":"gazelle+","bazel_tools":"bazel_tools","local_config_platform":"local_config_platform","main___download_0_linux_amd64":"rules_go++go_sdk+main___download_0_linux_amd64","main___download_0_darwin_amd64":"rules_go++go_sdk+main___download_0_darwin_amd64","main___download_0_darwin_arm64":"rules_go++go_sdk+main___download_0_darwin_arm64","main___download_0_linux_arm64":"rules_go++go_sdk+main___download_0_linux_arm64","main___download_0_windows_amd64":"rules_go++go_sdk+main___download_0_windows_amd64","main___download_0_windows_arm64":"rules_go++go_sdk+main___download_0_windows_arm64","rules_go__download_0_darwin_amd64":"rules_go++go_sdk+rules_go__download_0_darwin_amd64","rules_go__download_0_darwin_arm64":"rules_go++go_sdk+rules_go__download_0_darwin_arm64","rules_go__download_0_linux_arm64":"rules_go++go_sdk+rules_go__download_0_linux_arm64","rules_go__download_0_windows_amd64":"rules_go++go_sdk+rules_go__download_0_windows_amd64","rules_go__download_0_windows_arm64":"rules_go++go_sdk+rules_go__download_0_windows_arm64"}'
DEFS=$'\nHOST_COMPATIBLE_SDK = Label("@main___download_0_linux_amd64//:host_compatible_root_file")'

# run <case> <go.work text> [VAR=value ...]: host-go.sh in a fresh checkout and runner files, its
# output in $out and its status in $status.
run() {
  local name=$1 gowork=$2
  shift 2
  dir="$work/$name"
  mkdir -p "$dir/checkout"
  [ "$gowork" = none ] || printf '%s' "$gowork" > "$dir/checkout/go.work"
  : > "$dir/env" ; : > "$dir/path" ; : > "$dir/calls"
  status=0
  out=$(env PATH="$work/bin:$PATH" GITHUB_WORKSPACE="$dir/checkout" GITHUB_ENV="$dir/env" \
    GITHUB_PATH="$dir/path" STUB_CALLS="$dir/calls" \
    STUB_OUTPUT_BASE="$dir/base" STUB_MAP_main="$MAP_MAIN" STUB_MAP_rules_go="$MAP_RULES_GO" \
    STUB_MAP_label="$MAP_LABEL" STUB_DEFS="$DEFS" ACTIONS_ID_TOKEN_REQUEST_TOKEN=secret \
    ACTIONS_ID_TOKEN_REQUEST_URL=https://example.invalid "$@" bash "$host_go" 2>&1) || status=$?
}

GOWORK=$'go 1.27.3\n\nuse (\n\t./packages/daemon\n)\n'
calls() { grep -v '^oidc=' "$dir/calls"; }
written() { cat "$dir/env" "$dir/path"; }

echo "case: the fetched host-compatible SDK of go.work's version becomes the host go"
dir="$work/good"
sdk "$dir/base" go1.27.3
run good "$GOWORK"
check "it passes" "$(is "$status" 0)"
check "GOTOOLCHAIN=local and the SDK's repository path as GOROOT are the job's" \
  "$(is "$(cat "$dir/env")" "GOTOOLCHAIN=local"$'\n'"GOROOT=$dir/base/external/$SDK_REPO")"
check "the SDK's bin, then the GOPATH bin, go onto PATH" \
  "$(is "$(cat "$dir/path")" "$dir/base/external/$SDK_REPO/bin"$'\n'"$dir/base/gopath/bin")"
check "the GOPATH bin exists" "$([ -d "$dir/base/gopath/bin" ] && echo true || echo false)"
check "it runs only mod, fetch and info, which analyse no target, with no startup option of its own" \
  "$(is "$(calls | grep -cvE '^(mod|fetch|info) ')" 0)"
check "no OIDC request reaches Bazel" "$(is "$(grep '^oidc=' "$dir/calls" | sort -u)" oidc=unset)"

echo "case: an SDK repository that links into a repository contents cache keeps its path as GOROOT"
dir="$work/contents"
sdk "$dir/base" go1.27.3
run contents "$GOWORK" STUB_CONTENTS_CACHE="$work/contents/cache"
check "it passes" "$(is "$status" 0)"
check "GOROOT is the repository's path under the output base, not the cache entry it resolves to" \
  "$(contains "$(cat "$dir/env")" "^GOROOT=$dir/base/external/$SDK_REPO\$")"
check "and so is the PATH entry" "$(contains "$(cat "$dir/path")" "^$dir/base/external/$SDK_REPO/bin\$")"

echo "case: go.work's toolchain line wins over its go line, as rules_go reads it"
dir="$work/toolchain"
sdk "$dir/base" go1.27.4
run toolchain $'go 1.27.0\n\ntoolchain go1.27.4\n'
check "it passes with the toolchain's SDK" "$(is "$status" 0)"

echo "case: a main repository map printed with spaces and line breaks is read"
dir="$work/spaced"
sdk "$dir/base" go1.27.3
run spaced "$GOWORK" STUB_MAP_main="$(jq . <<< "$MAP_MAIN")"
check "it passes" "$(is "$status" 0)"

echo "case: a repository map that fails fails the step, naming the repository"
dir="$work/mapfail"
sdk "$dir/base" go1.27.3
run mapfail "$GOWORK" STUB_MAP_FAIL=rules_go
check "it fails" "$(is "$status" 1)"
check "naming the map" "$(contains "$out" "^::error::setup-bazel host-go: bazel mod dump_repo_mapping '$RULES_GO' failed")"
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: a main repository that maps no rules_go fails"
dir="$work/norulesgo"
run norulesgo "$GOWORK" STUB_MAP_main='{"bazel_tools":"bazel_tools"}'
check "it fails" "$(is "$status" 1)"
check "naming rules_go" "$(contains "$out" "^::error::setup-bazel host-go: the repository map of 'the main repository' names no rules_go$")"

echo "case: a rules_go that maps no label repository fails"
dir="$work/nolabel"
run nolabel "$GOWORK" STUB_MAP_rules_go='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk"}'
check "it fails" "$(is "$status" 1)"
check "naming go_host_compatible_sdk_label" "$(contains "$out" "names no go_host_compatible_sdk_label$")"

echo "case: a fetch of the SDK that fails fails the step, naming the repository"
dir="$work/fetchfail"
sdk "$dir/base" go1.27.3
run fetchfail "$GOWORK" STUB_FETCH_FAIL="$SDK_REPO"
check "it fails" "$(is "$status" 1)"
check "naming the fetch" "$(contains "$out" "^::error::setup-bazel host-go: bazel fetch --repo=@@$SDK_REPO failed")"
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: a failed info fails the step"
dir="$work/info"
sdk "$dir/base" go1.27.3
run info "$GOWORK" STUB_INFO_STATUS=1
check "it fails" "$(is "$status" 1)"
check "naming the info" "$(contains "$out" '^::error::setup-bazel host-go: bazel info output_base failed')"

echo "case: a defs.bzl that names no SDK fails, naming the file"
dir="$work/nodefs"
run nodefs "$GOWORK" STUB_DEFS='HOST_COMPATIBLE_SDK = None'
check "it fails" "$(is "$status" 1)"
check "naming defs.bzl" "$(contains "$out" "^::error::setup-bazel host-go: $dir/base/external/$LABEL_REPO/defs.bzl names no host-compatible Go SDK$")"

echo "case: a fetch that leaves no defs.bzl fails, naming the file"
dir="$work/nodefsfile"
run nodefsfile "$GOWORK" STUB_DEFS=none
check "it fails" "$(is "$status" 1)"
check "naming the missing defs.bzl" "$(contains "$out" "^::error::setup-bazel host-go: bazel fetch --repo=@@$LABEL_REPO left no $dir/base/external/$LABEL_REPO/defs.bzl$")"

echo "case: a label repository whose map lacks the SDK it names fails"
dir="$work/nosdkmap"
run nosdkmap "$GOWORK" STUB_MAP_label='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk"}'
check "it fails" "$(is "$status" 1)"
check "naming the SDK" "$(contains "$out" "names no $SDK_NAME$")"

echo "case: a missing SDK fails, naming the go it looked for"
run missing "$GOWORK"
dir="$work/missing"
check "it fails" "$(is "$status" 1)"
check "naming the path" "$(contains "$out" "^::error::setup-bazel host-go: Bazel's Go SDK $SDK_REPO holds no executable bin/go at $dir/base/external/$SDK_REPO/bin/go$")"
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: an SDK of another version fails, naming both versions"
dir="$work/wrong"
sdk "$dir/base" go1.26.7
run wrong "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the SDK's version and go.work's" "$(contains "$out" "^::error::setup-bazel host-go: Bazel's Go SDK at $dir/base/external/$SDK_REPO/bin/go is go1.26.7, and go.work names go1.27.3$")"
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: a go whose GOROOT holds another go fails"
dir="$work/goroot"
sdk "$dir/base" go1.27.3 "$work/elsewhere"
run goroot "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the GOROOT" "$(contains "$out" "env GOROOT is $work/elsewhere, whose bin/go is not $dir/base/external/$SDK_REPO/bin/go$")"

echo "case: a go whose go env GOROOT fails fails, naming the query"
dir="$work/gorootfail"
sdk "$dir/base" go1.27.3
run gorootfail "$GOWORK" STUB_GO_FAIL=GOROOT
check "it fails" "$(is "$status" 1)"
check "naming go env GOROOT" "$(contains "$out" "^::error::setup-bazel host-go: .* env GOROOT failed")"
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: a go whose go env GOPATH fails fails, naming the query"
dir="$work/gopathfail"
sdk "$dir/base" go1.27.3
run gopathfail "$GOWORK" STUB_GO_FAIL=GOPATH
check "it fails" "$(is "$status" 1)"
check "naming go env GOPATH" "$(contains "$out" "^::error::setup-bazel host-go: .* env GOPATH failed")"
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: a go.work with no Go version fails before Bazel runs"
run noversion $'use ./packages/daemon\n'
check "it fails" "$(is "$status" 1)"
check "naming go.work" "$(contains "$out" "^::error::go-version: $work/noversion/checkout/go.work names no Go version in a toolchain or go line$")"
check "Bazel never ran" "$(is "$(cat "$work/noversion/calls")" '')"

echo "case: a checkout with no go.work fails"
run nowork none
check "it fails" "$(is "$status" 1)"
check "naming the missing go.work" "$(contains "$out" "^::error::go-version: there is no $work/nowork/checkout/go.work")"

# version <case> <go.work text>: go-version.sh --output in a fresh checkout, its output in $out,
# its status in $status and what it wrote to the step's outputs in $outputs.
version() {
  local name=$1 gowork=$2
  dir="$work/version-$name"
  mkdir -p "$dir/checkout"
  printf '%s' "$gowork" > "$dir/checkout/go.work"
  : > "$dir/output"
  status=0
  out=$(env GITHUB_WORKSPACE="$dir/checkout" GITHUB_OUTPUT="$dir/output" bash "$go_version" --output 2>&1) || status=$?
  outputs=$(cat "$dir/output")
}

echo "case: the keys' Go version is go.work's, in setup-go's go-version form"
version go "$GOWORK"
check "it passes" "$(is "$status" 0)"
check "the output go-version is 1.27.3, as setup-go gives it" "$(is "$outputs" go-version=1.27.3)"

echo "case: the keys' Go version takes go.work's toolchain line first"
version toolchain $'go 1.27.0\n\ntoolchain go1.27.4\n'
check "the output go-version is the toolchain's" "$(is "$outputs" go-version=1.27.4)"

echo "case: a go.work version with no patch number fails, writing no output"
version nopatch $'go 1.27\n'
check "it fails" "$(is "$status" 1)"
check "naming the version" "$(contains "$out" "^::error::go-version: $dir/checkout/go.work names Go 1.27, which has no patch number$")"
check "and writes no output" "$(is "$outputs" '')"

echo "case: a release candidate has no patch number either"
version rc $'go 1.28rc1\n'
check "it fails" "$(is "$status" 1)"
check "and writes no output" "$(is "$outputs" '')"

summary "setup-bazel's host go comes from rules_go's host-compatible Go SDK of go.work's version, with no analysis, the keys' Go version is go.work's, and each broken copy fails by name"
