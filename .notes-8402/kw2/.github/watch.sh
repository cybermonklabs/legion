while :; do
  echo "$(date +%T.%1N) free $(awk '/^MemAvailable/{print int($2/1024)}' /proc/meminfo) load $(cut -d' ' -f1 /proc/loadavg) $(ps -eo rss=,etimes=,comm=,args= --sort=-rss | sed -n 1,7p | awk '{n=split($4,p,"/"); printf "| %d MiB %ss %s ", $1/1024, $2, p[n]}')"
  sleep 0.5
done
