# cycle.sh, for one look: the average size of a marked vector weighted by its size, for all versions and for one version of each issue at the three past times.
[ ! -e /work/tmp/state/look6 ] || exit 0; touch /work/tmp/state/look6
sed '/^ready || {/,$d' /work/tmp/live/full.sh > /work/tmp/full-functions.sh; . /work/tmp/full-functions.sh
echo "NAMED WEIGHTED S: rows, average, average weighted by size: $(q z_kept_Rs -F ' ' -c "select count(*), round(avg(spec_vector_bytes)), round(sum(spec_vector_bytes::numeric ^ 2) / sum(spec_vector_bytes)) from public.search_text_versions_spec where spec_vector = 'version'")"
echo "NAMED WEIGHTED S, the largest version of each issue: $(q z_kept_Rs -F ' ' -c "select count(*), round(avg(b)), round(sum(b::numeric ^ 2) / sum(b)) from (select max(spec_vector_bytes) b from public.search_text_versions_spec where spec_vector = 'version' group by id) s")"
echo "NAMED LOOK ENDS $? $(date -u +%T)"; exit 0
