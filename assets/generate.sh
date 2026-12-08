#!/bin/sh
set -eu

# renovate: datasource=npm depName=chart.js
CHARTJS_VERSION=4.5.1
# renovate: datasource=npm depName=temporal-polyfill
TEMPORAL_POLYFILL_VERSION=0.3.2

mkdir -p assets/dist
templ generate
tailwindcss -i assets/input.css -o assets/dist/styles.min.css --minify
curl -fsSL "https://cdn.jsdelivr.net/npm/chart.js@${CHARTJS_VERSION}/dist/chart.umd.min.js" -o assets/dist/chart.umd.min.js
curl -fsSL "https://cdn.jsdelivr.net/npm/temporal-polyfill@${TEMPORAL_POLYFILL_VERSION}/global.min.js" -o assets/dist/temporal-polyfill.global.min.js
