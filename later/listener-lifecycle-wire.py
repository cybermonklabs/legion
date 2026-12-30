from pathlib import Path
import sys


def apply(text):
    old = '''setting_flags LEGION_E2E_RUN="$work" TMPDIR="$work/tmp" PATH="$PATH" HOME="$work/dispatch-listener-home" \\
  NATS_URLS="$nats_url" ENVOY_MACHINE_ID=dispatch ENVOY_CONSUMER_NAMES=fixed \\
  ENVOY_API_TOKEN=host-records-isolated-listener "${dispatch_identity_listener_env[@]}"
start_held dispatch_listener port_dispatch_listener ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$work/bin/envoy-listener"
await_start dispatch_listener "$dispatch_listener_pid" 90 'Dispatch listener health' curl -fsS --max-time 5 -H 'Authorization: Bearer host-records-isolated-listener' "http://127.0.0.1:$port_dispatch_listener/healthz"
'''
    new = '''keep_port dispatch_listener_socket port_dispatch_listener
start_dispatch_listener() {
  setting_flags LEGION_E2E_RUN="$work" TMPDIR="$work/tmp" PATH="$PATH" HOME="$work/dispatch-listener-home" \\
    NATS_URLS="$nats_url" ENVOY_MACHINE_ID=dispatch ENVOY_CONSUMER_NAMES=fixed \\
    ENVOY_API_TOKEN=host-records-isolated-listener "${dispatch_identity_listener_env[@]}"
  start_kept dispatch_listener dispatch_listener_socket ENVOY_LISTEN_FD "${setting_flags[@]}" --env "PORT=$port_dispatch_listener" -- "$work/bin/envoy-listener"
  await_start dispatch_listener "$dispatch_listener_pid" 90 'Dispatch listener health' curl -fsS --max-time 5 -H 'Authorization: Bearer host-records-isolated-listener' "http://127.0.0.1:$port_dispatch_listener/healthz"
}
start_dispatch_listener
'''
    assert text.count(old) == 1, "dispatch listener startup drift"
    text = text.replace(old, new)
    marker = '    listener-stop) stop_pid "$listener_pid" ;;\n'
    assert text.count(marker) == 1, "listener operation drift"
    text = text.replace(marker, '''    listeners-stop) stop_pid "$listener_pid"; stop_pid "$dispatch_listener_pid" ;;
    listeners-start) start_listener; start_dispatch_listener ;;
''' + marker)
    return text


if __name__ == '__main__':
    path = Path(sys.argv[1])
    path.write_text(apply(path.read_text()))
