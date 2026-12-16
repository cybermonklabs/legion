# The fixture Dockerfile of bazel/oci/inputs-fixture.sh, never built: the pins gate holds
# pins/fetch-a.lock to its ARGs, blind_fetch reads them, and oci_layout_pull reads its FROM (a
# public alpine index in ghcr.io/cybermonklabs/legion/ci). A_SHA256 is the sha256 of
# upstream/a-1.tar.
ARG A_VERSION=1
ARG A_SHA256=252b000b73f096c11f177a893404495a3b2a95905645eb1ebbc73cdee426f1cd

FROM ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS base
