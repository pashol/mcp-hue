# mcp-hue

Control Philips Hue lights from an MCP client over Streamable HTTP. A single
Go container handles OAuth, talks to the bridge over local HTTPS, and runs
timed animations without further requests from the client. No idle polling.

Save scenes on the bridge, manage rooms and zones, configure automations,
and listen for live changes. You can also [flash a room or zone in sync](#synchronized-group-pulses)
with a custom pattern such as SOS. See [Tools](#tools) for the full list.

Sign in with an **OpenID Connect (OIDC)** provider such as Google or
Infomaniak. Infomaniak is the default, not a requirement. The included
configuration allows one account to use all 45 tools, including writes and deletions.

## Quick start

You need a Hue Bridge with the local v2 API, Docker Compose, a reverse proxy
with a public HTTPS hostname, and a web client registered with your OIDC provider.

```sh
git clone https://github.com/pashol/mcp-hue.git
cd mcp-hue
mkdir -p certs
umask 077
cp .env.example .env
openssl rand -hex 32
```

### 1. Configure OAuth and choose a sign-in provider

MCP clients use OAuth to access the server. The server uses OIDC to identify
the person signing in by their `sub` (subject) claim. An OAuth-only provider
without OIDC is not a drop-in replacement for this configuration.

Edit `.env`. Set `MCP_BASE_URL` to your external origin, e.g.
`https://hue.example.org`, without `/mcp` or a trailing slash. Store the random
value above as `MCP_OAUTH_SECRET`. Keep it and the `oauth` volume across upgrades.

Register `https://hue.example.org/login/callback` as the exact redirect URI
(replace the hostname with your own):

Choose the provider in `.env`. No YAML edits are needed.

| Provider | Register in | `OIDC_PROVIDER` | `OIDC_ISSUER` |
|---|---|---|---|
| Infomaniak (default) | Infomaniak Manager | `Infomaniak` | `https://login.infomaniak.com` |
| Google | Google Cloud → OAuth client → Web application | `Google` | `https://accounts.google.com` |

For another OIDC provider, use its exact discovery `issuer` URL and a
descriptive name for the sign-in button. The server requests `openid profile`.
For example, a Google setup in `.env` looks like this:

```dotenv
OIDC_PROVIDER=Google
OIDC_ISSUER=https://accounts.google.com
OIDC_CLIENT_ID=your-client-id.apps.googleusercontent.com
OIDC_CLIENT_SECRET=your-client-secret
OIDC_ALLOWED_SUB=your-google-subject
```

`OIDC_ALLOWED_SUB` is the selected provider's `sub` claim for your account.
Do not reuse another provider's subject ID or enter an email address. If unknown,
start with a random nonmatching value. Sign in yourself, check your subject
on the denial page, update `.env`, then run `docker compose up -d` again.

Existing Infomaniak installations can keep `INFOMANIAK_SUB` as a fallback.
`OIDC_ALLOWED_SUB` takes precedence. When switching providers, remove
`INFOMANIAK_SUB`, replace the client credentials and subject, and rotate
`MCP_OAUTH_SECRET` to sign out previously authorized clients.

### 2. Pair the bridge

Set `HUE_IP` to the bridge's LAN address. Use `HUE_HOST` for its certificate
DNS name; Compose maps this name to `HUE_IP`. Put the trusted Hue CA in
`certs/hue.pem` (public certificates only). See the
[Hue developer documentation](https://developers.meethue.com/).

Press the bridge link button and run this locally with your values:

```sh
host=bridge.example.org
ip=192.0.2.10
curl --cacert certs/hue.pem --resolve "$host:443:$ip" \
  "https://$host/api" -H 'Content-Type: application/json' \
  -d '{"devicetype":"mcp_hue#docker"}'
```

Store the returned `success.username` in `HUE_KEY`. Do not share the response.

**Older bridges without a DNS SAN:** Set `HUE_HOST` to a local alias such as
`bridge.example.org` and `HUE_CERT_SHA256` to the verified SHA-256 fingerprint
of the exact DER leaf certificate (lowercase hex, no colons). This replaces
CA and hostname checks only for the bridge. Certificate validity dates still
apply. Confirm the fingerprint independently before trusting it, and repeat
after certificate rotation. To inspect it:

```sh
openssl s_client -connect "$ip:443" </dev/null 2>/dev/null |
  openssl x509 -outform DER | sha256sum
```

For pairing with a legacy certificate, use the Hue application's local API
debugger or use curl with a **verified** public-key pin instead of `--cacert`:
`--insecure --pinnedpubkey "sha256//$SPKI_BASE64"`. This curl pin is the
base64 SHA-256 of the public key, not `HUE_CERT_SHA256`.

### 3. Start and connect

```sh
docker compose config -q
docker compose pull
docker compose up -d
```

The image is `ghcr.io/pashol/mcp-hue:latest` for Linux AMD64 and ARM64.
To build locally instead of pulling, run `docker build -t ghcr.io/pashol/mcp-hue:latest .`
and `docker compose up -d --pull never`.

**Upgrading:** Update the container image and the mounted
`hue.yaml` together. The new tools use routes handled by the updated Go
transport. Stop active animation jobs before restarting, then reconnect
your MCP client and check that it lists 45 tools.

Proxy the **whole origin**, including discovery, OAuth and login routes, to
`http://127.0.0.1:18081`. Forward the original host and scheme. The default
`HUE_BIND` is loopback. For a proxy container on the same Docker network,
use `http://hue:8081` and remove the published port if unnecessary.

Connect your client to `https://hue.example.org/mcp`. For OpenCode:

```sh
opencode mcp add hue --global --url https://hue.example.org/mcp
```

Open `/mcps`, select **hue**, sign in, then try `list_lights`.

## Tools

| Purpose | Tools |
|---|---|
| Discover | `list_lights`, `list_rooms`, `list_zones`, `list_scenes`, `list_devices` |
| Read sensors | `list_motion`, `list_temperature`, `list_light_level`, `list_device_power` |
| Control | `set_light`, `set_room`, `activate_scene` |
| Light settings | `set_color_temperature`, `set_powerup`, `get_room_status` |
| Scenes | `create_scene`, `update_scene`, `delete_scene` |
| Rooms | `create_room`, `update_room`, `delete_room` |
| Zones | `create_zone`, `update_zone`, `delete_zone` |
| Devices | `rename_device`, `discover_devices`, `get_discovery_status` |
| Automations | `list_automations`, `create_automation`, `update_automation`, `delete_automation` |
| Switches and sensors | `list_behavior_scripts`, `configure_switch` |
| Bridge | `get_bridge`, `update_bridge` |
| Live events | `get_events`, `wait_for_event` |
| Animate | `start_effect`, `color_loop`, `play_animation`, `play_group_animation`, `flash`, `transition` |
| Manage jobs | `effect_status`, `stop_effect` |

For `set_room` and `get_room_status`, use the `rid` of the room's `grouped_light` service, not
the room ID. For animations, pass **individual powered light IDs** from
`list_lights`. Check capabilities before requesting colors or native effects.

Example tool arguments (replace the example IDs):

```json
{
  "set_room": {"grouped_light_id":"group-id","dimming":{"brightness":30}},
  "set_light": {"id":"light-a","on":{"on":true}},
  "activate_scene": {"id":"scene-id","recall":{"action":"active"}},
  "create_scene": {"metadata":{"name":"Evening"},"group":{"rid":"room-id","rtype":"room"},"actions":[{"target":{"rid":"light-a","rtype":"light"},"action":{"on":{"on":true},"dimming":{"brightness":30},"color":{"xy":{"x":0.45,"y":0.4}}}}]},
  "update_scene": {"id":"scene-id","metadata":{"name":"Dusk"}},
  "create_room": {"metadata":{"name":"Bedroom","archetype":"bedroom"},"children":[{"rid":"device-id","rtype":"device"}]},
  "update_zone": {"id":"zone-id","children":[{"rid":"light-a","rtype":"light"}]},
  "set_color_temperature": {"id":"light-a","kelvin":2700},
  "set_powerup": {"id":"light-a","powerup":{"preset":"powerfail"}},
  "discover_devices": {"id":"discovery-id","action":{"action_type":"search"}},
  "update_automation": {"id":"instance-id","enabled":false},
  "update_bridge": {"owner_id":"bridge-device-id","metadata":{"name":"Home"}},
  "wait_for_event": {"timeout_seconds":5},
  "start_effect": {"light_ids":["light-a"],"effect":"candle","duration":600},
  "color_loop": {"light_ids":["light-b"],"duration":60,"interval_ms":1200},
  "play_animation": {"light_ids":["light-a","light-b"],"steps":[{"brightness":80},{"brightness":20}],"duration":15},
  "flash": {"light_ids":["light-a"],"duration":2},
  "transition": {"light_ids":["light-a"],"brightness":30,"duration":120},
  "effect_status": {"job_id":"returned-job-id"},
  "stop_effect": {"job_id":"returned-job-id"}
}
```

### Managing bridge resources

- To save current colors, read `list_lights` and supply exactly one action per
  light in the group, including lights that should be off. The example above
  assumes a one-light room. For rooms, match each light's `owner.rid` against
  the room's device children. For zones, use the light children directly.
  Copy writable states only. Use XY or `color_temperature.mirek` as
  appropriate. Supplying `actions` or `children` replaces the entire list.
  Rooms contain devices; zones contain lights. Delete by resource `id`.
- Kelvin is converted to nearest mirek (2000–6535 K; check the lamp's range).
  Power-up presets are `safety`, `powerfail`, `last_on_state` and `custom`.
- `get_discovery_status` supplies the discovery ID. Check it again after
  starting a search and use `list_devices` for results. `update_bridge`
  supports renaming only, via the owner device (`get_bridge` → `owner.rid`).
  The server checks this ownership before each rename.
- Use `list_behavior_scripts` to select a `script_id` and build `configuration`
  according to its `configuration_schema`. Pass both plus `enabled` to
  `create_automation`. `configure_switch` takes an existing behavior instance
  `id` from `list_automations` and its full replacement `configuration`.
  Before writing, the server resolves the instance's `script_id` against
  bridge scripts. Only `Hue Accessories`, `Tap Switch`, `Motion Sensor` and
  `Contact Sensor` are recognized. Unknown scripts or failed lookups block
  the write. Available scripts and settings depend on bridge firmware.
- Each event call opens a new SSE stream, with no replay. `get_events`
  collects one second of events. `wait_for_event` returns the first batch
  within 1–25 seconds (default 10). An idle stream returns empty `data`;
  malformed or oversized streams (over 1 MiB) fail.

### Animation jobs

Individual-light jobs run for 1–3600 seconds (default 60, or 2 for `flash`). One job can
control 1–8 lights, with one active job per light. `play_animation` repeats
1–32 steps, offset by one step per light. Native effects include `candle`,
`sparkle` and `glisten`. Animation writes are limited to five per second in
total, so frame timing may stretch.

Keep the `job_id`. `running` means accepted; check for `finished`, `stopped`
or `failed`. Cancellation and restoration are asynchronous. Jobs attempt to
restore the original values unless a manual override is detected. Successful
transitions keep their target. Stop jobs before restarting: job state is in
memory and lights can remain at the last setting.

### Synchronized group pulses

Use `play_group_animation` when all lights should pulse together. For a
wave that offsets each light by one step, use `play_animation` instead.

Try asking your MCP client:

> Flash SOS once in the living room at 80% brightness. Use 300 ms dots
> and 900 ms dashes, then restore each light and check the job status.

To call the tool directly, run `list_rooms` or `list_zones`, find the
target by `metadata.name`, and look in its `services` array. Copy the
`rid` where `rtype` is `grouped_light` into `grouped_light_id` below.
The room or zone's own `id` won't work.

The group must contain 1–8 lights. Keep its
membership fixed during playback. Each of 1–32 steps sends one group command
with zero transition. `on` and `duration_ms` (at least 200) are required;
`brightness` (1–100) is optional. `repeat` counts entire cycles (default 1).
Scheduled time including repeats cannot exceed one hour. Per-light checks,
bridge latency and the shared write limit can stretch the timing.

Example: SOS once. Set `repeat` to `2` to play the entire sequence twice.

```json
{
  "grouped_light_id": "group-id",
  "repeat": 1,
  "restore": true,
  "steps": [
    {"on":true,"brightness":80,"duration_ms":300}, {"on":false,"duration_ms":300},
    {"on":true,"duration_ms":300}, {"on":false,"duration_ms":300},
    {"on":true,"duration_ms":300}, {"on":false,"duration_ms":900},
    {"on":true,"duration_ms":900}, {"on":false,"duration_ms":300},
    {"on":true,"duration_ms":900}, {"on":false,"duration_ms":300},
    {"on":true,"duration_ms":900}, {"on":false,"duration_ms":900},
    {"on":true,"duration_ms":300}, {"on":false,"duration_ms":300},
    {"on":true,"duration_ms":300}, {"on":false,"duration_ms":300},
    {"on":true,"duration_ms":300}, {"on":false,"duration_ms":2100}
  ]
}
```

Use `effect_status` or `stop_effect` with the returned `job_id`. By default,
the job tries to restore each lamp's power and any changed brightness after
completion, stop or failure, skipping manual overrides. Set `restore: false`
to leave the lights at the last step.

## Development

Linux, Docker with BuildKit, OpenSSL and Python 3.12+:

```sh
docker build --target test --output=type=cacheonly .
docker build -t ghcr.io/pashol/mcp-hue:latest .
python3 -m venv .venv
.venv/bin/pip install httpx argon2-cffi pyyaml
git clone --depth 1 --branch v0.7.0 https://github.com/Marceltov/sesamcp .venv/sesa
PYTHONPATH=.venv/sesa/conformance .venv/bin/python -m unittest discover -s tests -v
PYTHONPATH=.venv/sesa/conformance .venv/bin/python tests/measure.py
```

Tests use a temporary local OAuth login and simulated HTTPS bridge, not
real credentials or lights. GitHub Actions tests pushes and pull requests
and publishes `latest` and `sha-<commit>` from `main` after tests pass.

## License and source

[AGPL-3.0-only](LICENSE). This project modifies the Go service from
[SesaMCP 0.7.0](https://github.com/Marceltov/sesamcp/tree/4cac5846b56541e2d9a8f879582f64393249e2b4).
The Dockerfile fetches checksum-pinned upstream source and integrates the
Go files here for Hue error handling, certificate pinning and animation jobs.
If you deploy a modified version, update the source link in `sesamcp.yaml`
to offer users the corresponding source.
