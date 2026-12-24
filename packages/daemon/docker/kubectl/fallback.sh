#!/bin/bash
legion_kubectl_incluster() {
    local serviceaccount="$1" fallback="$2" arg timeout='' value='' command='' create_source=''
    shift 2
    [ -z "${KUBECONFIG+x}" ] || return 1
    [ -n "${HOME:-}" ] || return 1
    [ -x "$HOME" ] || return 1
    if [ -e "$HOME/.kube" ] || [ -L "$HOME/.kube" ]; then
        [ -d "$HOME/.kube" ] && [ -x "$HOME/.kube" ] || return 1
    fi
    [ ! -e "$HOME/.kube/config" ] && [ ! -L "$HOME/.kube/config" ] || return 1
    [ ! -e "$HOME/.kube/.kubeconfig" ] && [ ! -L "$HOME/.kube/.kubeconfig" ] || return 1
    [ ! -e "$HOME/.kube/kuberc" ] && [ ! -L "$HOME/.kube/kuberc" ] || return 1
    [ -z "${KUBERC:-}" ] || [ "$KUBERC" = off ] || return 1
    [ -z "${KUBERNETES_MASTER:-}" ] || return 1
    [ -n "${KUBERNETES_SERVICE_HOST:-}" ] && [ "${KUBERNETES_SERVICE_PORT:-}" = 443 ] || return 1
    [ -r "$serviceaccount/token" ] && [ -r "$serviceaccount/ca.crt" ] && [ -r "$fallback" ] || return 1

    for arg; do
        case "$arg" in *--kuberc=*) return 1 ;; esac
        if [ -n "$value" ]; then
            case "$arg" in
            -) [ "$value" = filename ] || return 1 ;;
            -*) return 1 ;;
            esac
            value=
        else
            case "$arg" in
            --request-timeout)
                timeout=1
                value=1
                ;;
            --request-timeout=) return 1 ;;
            --request-timeout=*) timeout=1 ;;
            -f | --filename | -k | --kustomize)
                value=filename
                create_source=1
                ;;
            -f=* | --filename=* | -k=* | --kustomize=*) create_source=1 ;;
            --raw | -n | --namespace | -o | --output | -v | --v | -l | --selector | --field-selector | --sort-by | --chunk-size) value=1 ;;
            --raw=* | -n=* | --namespace=* | -o=* | --output=* | -v=* | --v=* | -l=* | --selector=* | --field-selector=* | \
                --watch | --watch=* | --watch-only | --watch-only=* | --sort-by=* | \
                --ignore-not-found | --ignore-not-found=* | --no-headers | --no-headers=* | \
                --all | --all=* | -A | --all-namespaces | --all-namespaces=* | --chunk-size=*) ;;
            -- | -*) return 1 ;;
            *)
                if [ -z "$command" ]; then
                    case "$arg" in
                    create) command=create ;;
                    get | describe | apply | delete | edit | patch | replace | scale | autoscale | \
                        expose | label | annotate | logs | attach | exec | port-forward | cp | wait | diff | \
                        explain | top | drain | cordon | uncordon | taint | cluster-info | api-resources | api-versions)
                        command=builtin
                        ;;
                    *) return 1 ;;
                    esac
                elif [ "$command" = create ]; then
                    case "$arg" in
                    namespace | quota | secret | configmap | serviceaccount | service | deployment | \
                        clusterrole | clusterrolebinding | role | rolebinding | poddisruptionbudget | \
                        priorityclass | job | cronjob | ingress | token) command=builtin ;;
                    *) return 1 ;;
                    esac
                fi
                ;;
            esac
        fi
    done
    [ -n "$timeout" ] && [ -n "$command" ] && [ -z "$value" ] || return 1
    [ "$command" != create ] || [ -n "$create_source" ] || return 1
    export KUBECONFIG="$fallback"
    return 0
}
