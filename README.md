<p align="center">
  <img src="https://raw.githubusercontent.com/klhq/telegram-gateway/main/assets/tg-gateway.png" alt="Telegram Gateway Logo" width="160" height="160" />
</p>

# Telegram Gateway

[![CI](https://github.com/klhq/telegram-gateway/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/klhq/telegram-gateway/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/klhq/telegram-gateway)](https://github.com/klhq/telegram-gateway/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/klhq/telegram-gateway)](go.mod)
[![Docker Pulls](https://img.shields.io/docker/pulls/klhq/telegram-gateway)](https://hub.docker.com/r/klhq/telegram-gateway)
[![License](https://img.shields.io/github/license/klhq/telegram-gateway)](LICENSE)

A small Go service that lets several services share one Telegram bot. Services send through `POST /send` and never hold the bot token. The gateway is the bot's only update receiver and routes button callbacks and commands back to the service that owns them.

## Why this exists

Many processes can call `sendMessage` with the same token, so sharing a bot does not by itself need a gateway. Three things do:

1. **The token stays in one place.** Services hold a gateway key instead, so a leak exposes less and rotating the bot token is a single change.
2. **Telegram's rate limits apply per bot.** Services sending on their own cannot see each other and collide on 429s. The gateway enforces one global and per-chat budget for all of them.
3. **Only one process can receive updates.** `getUpdates` allows a single consumer, so someone has to receive callbacks and commands and dispatch them.

## Design scope

The gateway is a transparent send path for one bot. Run one instance per bot, typically one per domain (for example infra alerts and trading alerts), so a fault in one domain cannot silence another.

It deliberately does not:

- Store message text. The [delivery log](#delivery-log) records metadata and the Telegram `message_id`; delivered text lives in Telegram.
- Merge or deduplicate alerts by content. Deciding that two alerts mean the same thing belongs to the sender.
- Wrap Telegram features such as streaming drafts or topic management.
- Coordinate several instances. Each bot has its own limits, so there is nothing to share.

---

## Architecture

```
                                  +-----------------------+
                                  |     Telegram API      |
                                  +-----------+-----------+
                                     ^        |
                              /send  |        | getUpdates
                              (POST) |        v (Long-polling)
                                  +-----------+-----------+
                                  |                       |
                                  |   Telegram Gateway    |
                                  |                       |
                                  +-----+-----------+-----+
                                        |           |
             [prefix1]:* callback (POST)|           | [prefix2]:* callback (POST)
                                        v           v
                            +-----------+---+   +---+-----------+
                            |   Service A   |   |   Service B   |
                            +---------------+   +---------------+
```

---

## Configuration

The gateway reads `config.json` from its working directory. Set `CONFIG_PATH` or pass `-config` to use another path. The public contract lives in [`config.schema.json`](config.schema.json).

Container deployments keep routes and rate limits in `config.json`. The standard Compose example reads the three secrets from a local `.env` file.

### Configuration Fields (`config.json`)

| Field | Type | Description | Default |
|---|---|---|---|
| `telegram_bot_token` | String | Legacy inline bot token. One token source is required after configuration sources are applied. | N/A |
| `telegram_chat_id` | Integer | Optional default target chat ID. Updates from it are accepted. | `0` |
| `telegram_thread_id` | Integer | Default forum topic in `telegram_chat_id`. Requires `telegram_chat_id`. See [Destinations](#destinations). | `0` |
| `destinations` | Array | Chat and topic pairs `/send` may post to, each `{"chat_id": ..., "message_thread_id": ...}`. Unset, any chat is allowed. See [Destinations](#destinations). | `[]` |
| `allowed_user_ids` | Array | Telegram user IDs allowed to press buttons and send routed messages. Unset, any user in an accepted chat is. | `[]` |
| `port` | String | Port for the gateway server to listen on. | `8000` |
| `gateway_api_key` | String | Legacy inline bearer token for `POST /send`. Callers using it are the client `legacy`. Secure mode requires this key or at least one entry in `clients`. | N/A |
| `clients` | Map | Named callers of `/send`, each with its own key from `api_key_env` or `api_key_file`. See [Client keys](#client-keys). | `{}` |
| `webhook_secret` | String | Optional shared secret key for signing forwarded callback webhooks (HMAC-SHA256). | N/A |
| `log_level` | String | Log verbosity filter: `DEBUG`, `INFO`, `WARN`, `ERROR`. | `INFO` |
| `routes` | Map | Dynamic mapping of payload prefixes to target backend URLs. | `{}` |
| `message_routes.commands` | Map | Bot command names (without `/`, 1 to 32 of `[a-z0-9_]`) mapped to receiver URLs for inbound messages. | `{}` |
| `message_routes.default` | String | Receiver URL for inbound messages that match no command. When unset, those messages are dropped. | N/A |
| `rate_limits.global_per_second` | Float | Maximum messages allowed bot-wide per second. | `30.0` |
| `rate_limits.chat_per_second` | Float | Maximum messages allowed per individual chat per second. | `1.0` |
| `rate_limits.max_wait_seconds` | Float | Longest time `/send` waits for a rate-limit slot before returning `429`. Must be at least `0` and below `9`; `0` fails at once when no slot is free. | `5` |
| `mode` | String | How updates arrive: `polling` (long-poll `getUpdates`) or `webhook` (Telegram POSTs to the gateway). | `polling` |
| `webhook_url` | String | Public base URL Telegram calls in webhook mode. Required when `mode` is `webhook`. | N/A |
| `webhook_path` | String | Path the gateway serves for Telegram's webhook calls. | `/webhook` |
| `telegram_webhook_secret` | String | Legacy inline secret Telegram sends in `X-Telegram-Bot-Api-Secret-Token`. Prefer `TELEGRAM_WEBHOOK_SECRET_FILE`. | N/A |

Example `config.json`:
```json
{
  "telegram_chat_id": 123456789,
  "port": "8000",
  "log_level": "INFO",
  "routes": {
    "strategy-a": "http://strategy-a:8080/telegram/callback"
  },
  "rate_limits": {
    "global_per_second": 30.0,
    "chat_per_second": 1.0
  }
}
```

### Environment and secret sources

| Variable | Purpose |
|---|---|
| `TELEGRAM_BOT_TOKEN` | Bot token value. |
| `TELEGRAM_BOT_TOKEN_FILE` | File containing the bot token. Overrides `TELEGRAM_BOT_TOKEN` and `telegram_bot_token`. |
| `GATEWAY_API_KEY` | Bearer token accepted by `POST /send`. |
| `GATEWAY_API_KEY_FILE` | File containing the gateway API key. Overrides `GATEWAY_API_KEY` and `gateway_api_key`. |
| `WEBHOOK_SECRET` | HMAC key used to sign forwarded callbacks. |
| `WEBHOOK_SECRET_FILE` | File containing the callback HMAC key. Overrides `WEBHOOK_SECRET` and `webhook_secret`. |
| `ROUTES_JSON` | JSON object containing the complete callback route map. |
| `ROUTES_FILE` | Path to a JSON file containing the complete callback route map. |
| `MESSAGE_ROUTES_JSON` | JSON object that replaces `message_routes`. |
| `TELEGRAM_CHAT_ID` | Overrides `telegram_chat_id`. |
| `TELEGRAM_THREAD_ID` | Overrides `telegram_thread_id`. |
| `DESTINATIONS_JSON` | JSON array that replaces `destinations`. |
| `ALLOWED_USER_IDS` | Comma-separated user IDs that replace `allowed_user_ids`. |
| `PORT` | Overrides `port`. |
| `LOG_LEVEL` | Overrides `log_level`. |
| `GLOBAL_RATE_LIMIT` | Overrides `rate_limits.global_per_second`. |
| `CHAT_RATE_LIMIT` | Overrides `rate_limits.chat_per_second`. |
| `RATE_LIMIT_MAX_WAIT_SECONDS` | Overrides `rate_limits.max_wait_seconds`. |
| `MODE` | Overrides `mode`. |
| `WEBHOOK_URL` | Overrides `webhook_url`. |
| `WEBHOOK_PATH` | Overrides `webhook_path`. |
| `TELEGRAM_WEBHOOK_SECRET` | Secret Telegram must send with webhook calls. |
| `TELEGRAM_WEBHOOK_SECRET_FILE` | File containing the webhook secret. Overrides `TELEGRAM_WEBHOOK_SECRET` and `telegram_webhook_secret`. |

The loader applies sources in this order:

1. Read `config.json` as the base configuration.
2. Apply direct environment variables.
3. Read `*_FILE` secrets, which take precedence over direct secret variables.
4. Apply `ROUTES_JSON` or `ROUTES_FILE`, replacing the route map from `config.json`.
5. Apply `MESSAGE_ROUTES_JSON`, replacing `message_routes` from `config.json`.
6. Apply `TELEGRAM_THREAD_ID`, `DESTINATIONS_JSON` and `ALLOWED_USER_IDS`, each replacing its `config.json` value.

Set either `ROUTES_JSON` or `ROUTES_FILE`. Startup fails if you set both. The legacy `COMB_ARB_URL` and `BOOK_ARB_URL` variables remain supported; a generic route source replaces them.

---

## Getting Started

### Prerequisites
- Go 1.26+ for source builds
- Docker & Docker Compose (optional)

### Running Locally
1. Copy the non-secret configuration:
   ```bash
   cp config.json.example config.json
   ```
2. Supply secrets and start the gateway:
   ```bash
   export TELEGRAM_BOT_TOKEN='<bot-token>'
   export GATEWAY_API_KEY='<gateway-api-key>'
   export WEBHOOK_SECRET='<callback-signing-secret>'
   go run .
   ```

The gateway refuses to start without `GATEWAY_API_KEY` or at least one entry in `clients`. Set `INSECURE_DEV_MODE=true` only for an isolated development environment.

### Running the published image

Published images are available from GitHub Container Registry as
`ghcr.io/klhq/telegram-gateway` and Docker Hub as
`docker.io/klhq/telegram-gateway`. Docker Hub publishing moved from the
legacy `lazyskyline` namespace to `klhq`; update existing deployments to the
new image name before their next upgrade.

To pull from Docker Hub directly:

```bash
docker pull klhq/telegram-gateway:latest
```

For the Compose example, set the image in `.env`:

```dotenv
TELEGRAM_GATEWAY_IMAGE=docker.io/klhq/telegram-gateway:latest
```

Download `compose.example.yaml`, `.env.example`, and `config.json.example` from this repository (or its release bundle) into an empty deployment directory, then create the local files:

```bash
cp compose.example.yaml compose.yaml
cp .env.example .env
cp config.json.example config.json
chmod 600 .env
```

Edit `.env` and set `TELEGRAM_BOT_TOKEN`, `GATEWAY_API_KEY`, and `WEBHOOK_SECRET`. Set `TELEGRAM_GATEWAY_IMAGE` to a release tag before deploying to a long-lived server. Edit `config.json` to add your strategy routes.

Start the gateway:

```bash
docker compose pull
docker compose up -d
```

The example binds the gateway to `127.0.0.1:8000`. Change the port mapping or attach an internal Docker network when another host or container must call `/send`.

Edit `config.json` to add or change callback routes, then restart the gateway because it reads configuration during startup:

```bash
docker compose restart gateway
```

To upgrade, change `TELEGRAM_GATEWAY_IMAGE` in `.env`, then recreate the service:

```bash
docker compose pull
docker compose up -d
```

### Secret manager deployments

The gateway also accepts `TELEGRAM_BOT_TOKEN_FILE`, `GATEWAY_API_KEY_FILE`, and `WEBHOOK_SECRET_FILE`. Use those variables when Komodo, Kubernetes, CI/CD, or another deployment platform mounts secrets as files. File-backed values override the matching values in `.env`.

### Running the development stack

The repository Compose file builds the current checkout and starts two mock receivers plus Prometheus:

```bash
docker compose up --build
```

It uses [`docker/config.json`](docker/config.json).

---

## API Endpoints

### 1. Send Message (`POST /send`)
Allows downstream services to send a message to a specific chat. Callers authenticate with `Authorization: Bearer <key>`, using either their own client key or `gateway_api_key`.

#### Client keys
Each service can have its own key, so the gateway knows who sent each message and one service's key can be revoked without touching the others. Keys come from the environment or a file, never from `config.json`:

```json
{
  "clients": {
    "btc-quant": { "api_key_env": "BTC_QUANT_GATEWAY_KEY" },
    "notify": { "api_key_file": "/run/secrets/notify_gateway_key" }
  }
}
```

Client names are 1 to 32 characters of `a-z`, `0-9`, `_` and `-`, starting with a letter or digit. `legacy` and `unauthenticated` are reserved. Startup fails when a key source is unset or empty, or when two clients, or a client and `gateway_api_key`, share a key.

Requests that use `gateway_api_key` keep working and count as the client `legacy`. To migrate a service, add its entry, give it the new key, and restart the gateway. When no service uses `gateway_api_key` any more, remove it.

#### Request Schema
* `chat_id` (Integer): Target chat. When omitted, the message goes to `telegram_chat_id` and `telegram_thread_id`.
* `message_thread_id` (Integer, optional): Forum topic to post into, for a supergroup with topics enabled. When omitted, the message goes to the chat itself, or to `telegram_thread_id` when `chat_id` is omitted too.
* `text` (String): **Required.** Message content.
* `parse_mode` (String, optional): Formatting style: `Markdown`, `HTML`, or `MarkdownV2`. When omitted, the gateway sends plain text.

When using a parse mode, callers must escape any interpolated untrusted values according to that mode's Telegram escaping rules. The gateway deliberately does not sanitize message text, because doing so would corrupt intentionally formatted messages.
* `disable_web_page_preview` (Boolean): Suppresses link webpage previews if `true`.
* `disable_notification` (Boolean): Delivers the message silently (no sound/vibe) if `true`.
* `reply_markup` (Object): InlineKeyboardMarkup definition.

#### Destinations
A gateway serves one bot, and one bot has one job, so it should post only to that job's chats and topics. List them in `destinations`:

```json
{
  "telegram_chat_id": -1001234567890,
  "telegram_thread_id": 127,
  "destinations": [
    { "chat_id": -1001234567890, "message_thread_id": 132 },
    { "chat_id": 123456789 }
  ],
  "allowed_user_ids": [123456789]
}
```

A request with no `chat_id` goes to the default topic, here 127. The default destination is always allowed. A pair without `message_thread_id` allows only messages without a topic in that chat. Any other chat or topic returns `403` and nothing is sent. Startup fails on a negative topic, a missing `chat_id`, a duplicate pair, or `telegram_thread_id` without `telegram_chat_id`.

The gateway also accepts callbacks and messages from every chat in `destinations`, besides `telegram_chat_id`. Any member of a group can press a button, so set `allowed_user_ids` when the bot posts buttons in a group.

Telegram lets a bot send about 20 messages per minute to one group, against about one per second to a private chat. For a bot that posts to a group, set `rate_limits.chat_per_second` to about `0.33`, so the gateway answers `429` before Telegram does.

#### Request Example
```bash
curl -X POST http://localhost:8000/send \
  -H "Authorization: Bearer some-secure-key" \
  -H "Content-Type: application/json" \
  -d '{
    "chat_id": 123456789,
    "text": "🚨 *ALERT*: Action detected! Link: https://example.com",
    "disable_web_page_preview": true,
    "disable_notification": true
  }'
```

#### Response Example
```json
{
  "message_id": 999,
  "chat_id": 123456789
}
```

#### Status Codes
Every request finishes within 9 seconds. Errors return `{"error": "<reason>"}`.

| Status | Meaning | Retry? |
|---|---|---|
| `200` | Telegram accepted the message. | No |
| `400` | The request is invalid, or Telegram rejected the message, for example a formatting error. `error` holds Telegram's reason. | No, fix the request |
| `401` | Missing or wrong API key. | No |
| `403` | The destination is not in `destinations`, or Telegram refused delivery, for example because the user blocked the bot. | No |
| `429` | No rate-limit slot within `rate_limits.max_wait_seconds`, or Telegram returned 429. Nothing was sent. | After `Retry-After` seconds |
| `502` | Telegram could not be reached, or failed in a way the caller cannot fix. | Yes |
| `503` | The caller disconnected while waiting for a rate-limit slot. Nothing was sent. | Yes |
| `504` | Telegram did not answer in time. The message may have been delivered. | Yes, but it may duplicate |

Retrying a `502` or `504` can deliver the message twice: the gateway cannot tell whether Telegram accepted it.

#### Delivery log
Every `/send` request, whatever its outcome, writes one JSON log line with `"msg":"send"`:

```json
{"level":"INFO","msg":"send","client":"notify","status":200,"duration_ms":143,"correlation_id":"send-1a2b3c4d5e6f7a8b","chat_id":123456789,"text_length":87,"parse_mode":"MarkdownV2","message_id":999}
```

| Field | Present | Meaning |
|---|---|---|
| `client` | always | Client name, `legacy`, or `unauthenticated` |
| `status` | always | HTTP status returned to the caller |
| `duration_ms` | always | Time spent handling the request |
| `correlation_id` | once authenticated | Also returned in `X-Correlation-ID` |
| `chat_id`, `text_length` | once the request is valid | Target chat and text length in characters |
| `message_thread_id`, `parse_mode` | when set | As sent by the caller |
| `message_id` | on success | Finds the delivered message in Telegram |
| `error` | on failure | Telegram's description or the gateway's reason |

Failures reaching Telegram (`502`, `504`) log at `ERROR`, `429` and `503` at `WARN`, everything else at `INFO`. The gateway never logs message text or reply markup: delivered text lives in Telegram, and `message_id` points to it.

### Edit Message (`POST /edit`)
Changes the text of a message the bot sent, for example to mark an approval request as handled. It takes the same keys as `/send` and shares its rate limits, status codes and error bodies.

* `chat_id` (Integer): **Required.** Chat of the message. With `destinations` set, the chat must be the default chat or appear in `destinations`.
* `message_id` (Integer): **Required.** The message to edit, as `/send` returned it.
* `text` (String): **Required.** New message text.
* `parse_mode`, `disable_web_page_preview`, `reply_markup`: As for `/send`. Omitting `reply_markup` removes the message's buttons.

```bash
curl -X POST http://localhost:8000/edit \
  -H "Authorization: Bearer some-secure-key" \
  -H "Content-Type: application/json" \
  -d '{"chat_id": 123456789, "message_id": 999, "text": "Approved"}'
```

A success returns `{"ok": true, "message_id": 999}`. When the message already shows the requested text and buttons, Telegram refuses the edit as "message is not modified"; the gateway returns `200`, since the message is as the caller asked. Each request writes one delivery log line with `"msg":"edit"` and the fields of a `send` line, except `message_thread_id`.

---

### 2. Inbound Callback Forwarding (Gateway -> Downstream)
When a user interacts with inline keyboard buttons, the gateway routes the callback query to the appropriate service based on prefix mapping. A route matches when the callback data starts with its prefix followed by `:`. When several routes match, the longest prefix wins, so `a:b` takes precedence over `a`.

#### Header Signature Validation
If `webhook_secret` is set, the gateway signs the payload using HMAC-SHA256 and attaches the signature hex-string under:
`X-Gateway-Signature: <hex_signature>`

Downstream clients must compute the HMAC of the raw request body using the shared secret and perform constant-time comparison to verify payload authenticity and integrity.

#### Forwarded Payload Shape
```json
{
  "callback_query_id": "1234567890123456",
  "from_id": 987654321,
  "username": "developer_user",
  "chat_id": 123456789,
  "message_id": 999,
  "data": "receiver-a:approve:ev1"
}
```

---

### 3. Inbound Message Forwarding (Gateway -> Downstream)
When a user sends the bot a message, the gateway picks a receiver from `message_routes`:

1. If the text starts with `/<command>` or `/<command>@<bot username>` and `<command>` is in `message_routes.commands`, the message goes to that URL. Command names are matched case-insensitively. A command addressed to another bot does not match.
2. Otherwise the message goes to `message_routes.default`, if set.
3. Otherwise the gateway drops it.

When `telegram_chat_id` or `destinations` is set, messages from other chats are dropped, and so are callbacks. When `allowed_user_ids` is set, messages and callbacks from other users are dropped; a rejected callback is answered with a notice.

The gateway POSTs the Telegram update object exactly as Telegram sent it, so the receiver sees every field, including ones this gateway does not model. Requests carry `X-Gateway-Signature` when `webhook_secret` is set, plus `X-Correlation-ID`. Transport errors and 5xx responses are retried up to 3 times within 5 seconds. The gateway ignores the response body, so reply through `/send`.

The gateway asks Telegram only for `message` and `callback_query` updates.

```json
{
  "update_id": 10000,
  "message": {
    "message_id": 42,
    "from": {"id": 987654321, "is_bot": false, "first_name": "Dev"},
    "chat": {"id": 123456789, "type": "private"},
    "date": 1765100000,
    "text": "/status now"
  }
}
```

---

### 4. Prometheus Metrics (`GET /metrics`)
Exposes telemetry indicators for scrapers (e.g. Prometheus):
* `telegram_gateway_incoming_updates_total`: Incoming updates from Telegram, labeled by `type` (`message`, `callback` or `other`).
* `telegram_gateway_callback_forward_total`: Forwarded callback metrics.
* `telegram_gateway_callback_forward_duration_seconds`: Hook latency histogram.
* `telegram_gateway_message_forward_total`: Inbound message outcomes, labeled by `route` (`command:<name>`, `default` or `none`) and `status`.
* `telegram_gateway_send_requests_total`: `/send` and `/edit` requests, labeled by `status`, `client` (a client name, `legacy`, or `unauthenticated` for a rejected key) and `endpoint` (`send` or `edit`).

---

### 5. Health Check (`GET /health`)
Liveness. Returns `200 OK` while the process serves HTTP:
```json
{"status":"ok"}
```

### 6. Readiness (`GET /ready`)
Returns `200 OK` when the gateway received updates from Telegram in the last 2 minutes (a successful poll, or a webhook call), and `503` otherwise:
```json
{"status":"ok","seconds_since_poll":12}
```

### 7. Telegram Webhook (`POST /webhook`)
Served only when `mode` is `webhook`, at `webhook_path`. At startup the gateway registers `webhook_url` + `webhook_path` with Telegram, along with `telegram_webhook_secret` when set. Requests without the matching `X-Telegram-Bot-Api-Secret-Token` get `401`.
