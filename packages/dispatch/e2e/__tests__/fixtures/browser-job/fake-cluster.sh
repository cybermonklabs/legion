#!/usr/bin/env bash
# A stand-in for kubectl, gcloud and gh (FAKE_NAME names which), for browser-job.test.ts's runs of
# browser-job.sh against a catalog, a MultiKueue manager, a worker and a bucket that are not there.
# Each call appends "<name> <arguments>" to FAKE_CALLED. The catalog names one manager and one
# worker of example-builds; the manager's server dry run takes the Job, `create` answers the Job
# legion-browser-job-t1 after FAKE_CREATE_SLEEP seconds, its Workload is admitted on the worker at
# once, and its pod pod-1 has ended. Each read of the Job's conditions takes the next word of
# FAKE_JOB_STATES (the last one again once they run out; FAKE_STATE keeps the count): `fail`, a
# read that cannot reach the server; `notfound`, the manager's NotFound; `running`, no condition;
# any other word, that condition True. The pod's log is BJ-DONE, after FAKE_LOGS_SLEEP seconds of
# a follow that a kill ends. The bucket and Cloud Logging refuse every read.
echo "$FAKE_NAME $*" >> "$FAKE_CALLED"
case $FAKE_NAME in
  gh)
    case $1 in
      auth) exit 0 ;;
      api)
        case $2 in
          */catalog/index.json\?*) echo '{"programs":{"cluster":{"file":"cluster.json"},"cluster-grants":{"file":"grants.json"}}}' ;;
          */cluster.json\?*) echo '{"clusters":[{"name":"manager","location":"here","project":"p","manager":true}]}' ;;
          */grants.json\?*) echo '{"clusters":[{"name":"worker","location":"here","project":"p","buildNamespaces":[{"name":"example-builds","submit":true}]}]}' ;;
          *) exit 1 ;;
        esac
        ;;
      *) exit 1 ;;
    esac
    ;;
  gcloud)
    case "$1 $2" in
      "container clusters") exit 0 ;;
      *) echo "gcloud: no such object" >&2; exit 1 ;;
    esac
    ;;
  kubectl)
    shift 4 # --context <context> -n <namespace>
    case $* in
      "create --dry-run=server"*) echo kueue.x-k8s.io/multikueue ;;
      "create -f"*)
        sleep "${FAKE_CREATE_SLEEP:-0}"
        echo legion-browser-job-t1
        ;;
      "get job "*"{.metadata.uid}"*) echo uid-1 ;;
      "get job "*)
        read -ra states <<< "${FAKE_JOB_STATES:-Complete}"
        reads=$(cat "$FAKE_STATE/reads" 2> /dev/null || echo 0)
        echo $((reads + 1)) > "$FAKE_STATE/reads"
        state=${states[$reads]:-${states[-1]}}
        case $state in
          fail) echo "Unable to connect to the server: dial tcp 10.0.0.1:443: i/o timeout" >&2; exit 1 ;;
          notfound) echo 'Error from server (NotFound): jobs.batch "legion-browser-job-t1" not found' >&2; exit 1 ;;
          running) echo "" ;;
          *) echo " $state=True" ;;
        esac
        ;;
      "get workloads"*) echo worker ;;
      "get pods "*) echo pod-1 ;;
      "get pod pod-1"*) echo '{"terminated":{"exitCode":0}}' ;;
      "logs -f"*)
        sleep "${FAKE_LOGS_SLEEP:-0}" &
        wait $!
        echo BJ-DONE
        ;;
      "delete job"*) exit 0 ;;
      *) echo "kubectl stand-in: no answer for $*" >&2; exit 1 ;;
    esac
    ;;
esac
