# Meridian

[![CI](https://github.com/drewbitt/meridian/actions/workflows/ci.yml/badge.svg)](https://github.com/drewbitt/meridian/actions/workflows/ci.yml)
[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue)](LICENSE)

A self-hosted sleep tracker with sleep debt estimates, daily energy forecasts, and habit reminders via ntfy. Meridian runs as one Go binary and stores its data in PocketBase and SQLite. [Model and limitations](docs/model-validation.md)

## Run

```sh
curl -fLO https://raw.githubusercontent.com/drewbitt/meridian/main/compose.yaml
docker compose up -d
```

Create your account at [http://127.0.0.1:8090](http://127.0.0.1:8090). Registration closes after the first account by default. Set deployment overrides in `.env` beside `compose.yaml`. The image follows the `beta` channel by default. Set `MERIDIAN_TAG` to a version for controlled upgrades. [Environment variables](.env.example)

## Add sleep

| Source | How to add it |
| --- | --- |
| Manual | Open **Sleep** and use **Log sleep** |
| Google Health, including Fitbit and Pixel Watch | Connect in **Settings** for sync every 30 minutes. [OAuth setup](docs/google-health.md) |
| Health Connect | Upload a compatible sleep-session JSON export |
| Apple Health | Upload a ZIP or `export.xml` |
| Gadgetbridge | Upload a SQLite database with Xiaomi sleep-time, legacy session, or Mi Band/Huami activity samples |

Set your time zone, sleep need, location, and optional ntfy credentials in **Settings**.

## Back up and update

Stop Meridian before copying `/pb_data`, which contains the SQLite database and PocketBase state. Keep a copy off the host.

```sh
docker compose stop
docker compose cp meridian:/pb_data ./meridian-backup
docker compose pull
docker compose up -d
```

To restore, stop Meridian and copy the backup contents into `/pb_data` before starting it again. Use a new backup directory for each upgrade.

## Develop

Install mise, clone this repository, and run these commands from the checkout. [Install mise](https://mise.jdx.dev/getting-started.html)

```sh
mise trust
mise install
mise run dev
```

`mise run dev` watches Go, templates, and CSS on port 8090. Run `mise run check` for the Go CI checks or `mise tasks` to see the other tasks. The optional Git hook runs the same checks when you configure `git config core.hooksPath .githooks`.

For a local container build, use `docker compose -f compose.yaml -f compose.dev.yaml up --build`. For agent-assisted Go work, initialize the guides with `git submodule update --init .agents/skills`.
