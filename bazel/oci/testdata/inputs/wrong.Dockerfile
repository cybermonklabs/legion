# The fixture Dockerfile with the last hex digit of the FROM digest changed:
# fixture_wrong_oci_layout_pull reads it, and ghcr.io serves no blob of that digest.
ARG A_VERSION=1
ARG A_SHA256=252b000b73f096c11f177a893404495a3b2a95905645eb1ebbc73cdee426f1cd

FROM ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71b0 AS base
