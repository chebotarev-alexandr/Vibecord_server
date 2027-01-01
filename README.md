# Vibecord — сервер

Лёгкий сервер для Discord-подобного мессенджера: **один Go-бинарник**, REST + WebSocket, хранилище — один JSON-файл.
Сервер занимается только текстом и сигналингом WebRTC: голос, видео и стрим экрана идут напрямую между клиентами (mesh), поэтому нагрузка на сервер копеечная.

Клиент (Electron) — отдельный репозиторий: [Vibecord_client](https://github.com/chebotarev-alexandr/Vibecord_client).

## Готовые сборки

Бинарники для Linux, macOS и Windows (amd64/arm64) + `SHA256SUMS.txt` прикрепляются к релизу:
**[Releases → Vibecord_server](https://github.com/chebotarev-alexandr/Vibecord_server/releases)**

Сборка происходит автоматически в GitHub Actions по тегу `v*` (`.github/workflows/build.yml`).

## Возможности

- серверы (гильдии) с инвайт-кодом;
- текстовые каналы с историей;
- голосовые каналы с правами: кто может подключаться / говорить / стримить (`all` / `admin` / `none`);
- WebSocket-сигналинг: `voice_join` / `voice_leave` / `voice_state` / relay offer-answer-candidate;
- при подключении клиент сразу получает снимок голосовых комнат своих гильдий (`voice_update`), чтобы сайдбар показал участников без ожидания событий;
- общий секрет: доступ к API и WS только с ключом;
- ICE-серверы отдаются клиенту по `GET /api/ice` (STUN + опционально TURN из env).

## Сборка

Нужен Go 1.22+.

```bash
go mod tidy
go build -o discord-lite-server .
```

## Запуск

```bash
./discord-lite-server -addr :8080 -data ./data.json
```

Флаги и переменные окружения:

| Флаг / env | По умолчанию | Назначение |
|---|---|---|
| `-addr` | `:8080` | адрес прослушивания |
| `-data` | `./data.json` | файл с данными (пользователи, серверы, каналы, сообщения) |
| `-secret` / `DL_SECRET` | пусто | общий секрет: если задан, все `/api/*` и `/ws` требуют его (см. «Безопасность») |
| `TURN_URL`, `TURN_USER`, `TURN_PASS` | — | опционально TURN для сложного NAT |

Бэкап — достаточно скопировать `data.json`. Сообщения обрезаются до последних 500 на канал, клиенту отдаются последние 100.

## Безопасность

- **Общий секрет.** Если задан `-secret` (или env `DL_SECRET`), сервер отклоняет с `401 bad secret` любой запрос `/api/*` и `/ws` без заголовка `X-DL-Secret` (или query-параметра `?secret=`). Сравнение — `subtle.ConstantTimeCompare`. `OPTIONS` (CORS preflight) пропускается без секрета. Без секрета сервер открыт для всех — **для публичного VPS задавай его обязательно**.
- Пароли хранятся bcrypt-хешами, токены — случайные 48 hex-символов.
- Сервер говорит по HTTP (REST + WS). Наружу за HTTPS-прокси (Caddy/nginx): проксировать `/api/*` и `/ws` с поддержкой WebSocket.
- `data.json` содержит хеши паролей и токены — в репозиторий не коммитится (`.gitignore`), не выкладывай его наружу.

## Docker

```bash
docker build -t discord-lite-server .
docker run -d --name vibecord \
  -p 8080:8080 \
  -v vibecord-data:/data \
  -e DL_SECRET=change-me \
  discord-lite-server
```

## systemd

Бинарник в `/opt/discord-lite/`, рядом `data.json`, юнит — в `deploy/discord-lite.service` (поправь пути и `DL_SECRET`):

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now discord-lite
```

## REST API

Защищённые ручки требуют `Authorization: Bearer <token>`; при заданном секрете — ещё и `X-DL-Secret`.

| Метод | Путь | Назначение |
|---|---|---|
| POST | `/api/auth/register` | `{username,password}` → `{token,user}` |
| POST | `/api/auth/login` | `{username,password}` → `{token,user}` |
| GET | `/api/me` | пользователь + его серверы (с каналами и участниками) |
| POST | `/api/guilds` | создать сервер (появятся `general` — текст, `General` — голос) |
| POST | `/api/guilds/join` | `{code}` — войти по инвайту |
| GET | `/api/guilds/{id}` | сервер целиком |
| POST | `/api/guilds/{id}/channels` | создать канал (админ) |
| PATCH | `/api/channels/{id}` | имя + права (админ) |
| DELETE | `/api/channels/{id}` | удалить канал (админ) |
| POST | `/api/guilds/{id}/invite` | перегенерировать инвайт (админ) |
| GET | `/api/channels/{id}/messages` | последние 100 сообщений |
| GET | `/api/ice` | ICE-серверы для клиента |

## WebSocket `/ws?token=<token>&secret=<secret>`

Клиент → сервер:

```jsonc
{"type":"text","channelId":"...","content":"привет"}
{"type":"voice_join","channelId":"..."}
{"type":"voice_leave"}
{"type":"voice_state","channelId":"...","mic":true,"cam":false,"screen":true}
{"type":"signal","to":"<userId>","data":{ /* offer/answer/candidate */ }}
{"type":"ping"}
```

Сервер → клиент:

```jsonc
{"type":"message","channelId":"...","message":{...}}
{"type":"voice_update","channelId":"...","participants":[{userId,username,mic,cam,screen}]}
{"type":"signal","from":"<userId>","data":{...}}
{"type":"guild_update","guild":{...}}
{"type":"channel_update","channel":{...}}
{"type":"channel_delete","channelId":"..."}
{"type":"error","message":"..."}
```

Права проверяются на сервере: `connect` — при `voice_join`, `speak`/`stream` — при `voice_state`.

## Ограничения

- **Mesh-архитектура**: медиа идёт напрямую между участниками (N−1 потоков на каждого). Комфортно 2–4 человека с активным видео; для 10+ нужен SFU.
- **TURN**: за симметричным NAT / мобильным интернетом без TURN соединение может не подняться — подними coturn и задай `TURN_*`.
- Хранилище — один JSON-файл с мьютексом; для дружеского сервера этого достаточно.
