# The download_retry_sites filter's gate: what job download-retry reads. No output hands the filter
# on; download-retry.py says why.
GATE = gate("download_retry_sites", RETRY_JOB, called_job=RETRY_JOB, reads=RETRY_SITE_READS)
