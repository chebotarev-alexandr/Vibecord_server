# Vibecord — сервер

Сервер для Discord-подобного мессенджера: **один Go-бинарник**, REST + WebSocket, хранилище — **PostgreSQL**.
Сервер занимается только текстом, правами и сигналингом WebRTC: голос, видео и стрим экрана идут напрямую между клиентами (mesh), поэтому нагрузка на сервер копеечная.

Клиент (Electron) — отдельный репозиторий: [Vibecord_client](https://github.com/chebotarev-alexandr/Vibecord_client).

## Готовые сборки

Бинарники для Linux, macOS и Windows (amd64/arm64) + `SHA256SUMS.txt` прикрепляются к релизу:
**[Releases → Vibecord_server](https://github.com/chebotarev-alexandr/Vibecord_server/releases)**

Сборка происходит автоматически в GitHub Actions по тегу `v*` (`.github/workflows/build.yml`).

## Возможности

- серверы (гильдии) с инвайт-кодом, текстовые и голосовые каналы;
- **ролевая система как в Discord**: роли с цветом и набором прав, `@everyone`-роль по умолчанию, назначение ролей участникам;
- **права на канал** через переопределения (allow/deny) для ролей и пользователей; эффективные права считаются как в Discord (база → @everyone в канале → роли → личные);
- **личные сообщения** (DM) с непрочитанными;
- **чат**: история, вложения (картинки/аудио/видео/файлы до 25 МБ), счётчики непрочитанных по каналам;
- **саундпад**: загрузка коротких звуков в гильдию, воспроизведение в голосовом канале, право `UseSoundboard` для ролей; плюс встроенные «рекомендуемые» звуки (quack, sad horn, ba dum tss, дигидиги, зиги зиги, Добри — `assets/sounds/*.wav`, вшиты в бинарь через `go:embed` и раздаются по `/files/builtin/…`);
- **WebSocket-сигналинг** голоса, снимок голосовых комнат при подключении;
- **мультиустройство**: один пользователь может быть залогинен на нескольких устройствах; голос принадлежит тому устройству, которое подключилось последним (остальным приходит `voice_taken`);
- общий секрет: доступ к API и WS только с ключом;
- ICE-серверы отдаются клиенту по `GET /api/ice` (STUN + опционально TURN из env).

## База данных

PostgreSQL. Поднять локально:

```bash
POSTGRES_PASSWORD=секрет docker compose -f docker-compose.pg.yml up -d
```

Схема создаётся автоматически при старте. Таблицы: `users`, `tokens`, `guilds`, `members`, `roles`, `member_roles`, `channels`, `messages`, `attachments`, `dm_channels`, `dm_messages`, `reads`, `soundboard`.

Импорт старой JSON-базы (`data.json` версий до 1.3): запустить бинарник с `-import-legacy ./data.json` (сработает только на пустой базе).

## Сборка

Нужен Go 1.22+.

```bash
go mod tidy
go build -o vibecord-server .
```

## Запуск

```bash
export DL_DB='postgres://vibecord:pass@127.0.0.1:5433/vibecord?sslmode=disable'
export DL_MEDIA=/var/lib/vibecord/media
export DL_SECRET='общий-секрет'
./vibecord-server -addr :8080
```

Флаги и переменные окружения:

| Флаг / env | По умолчанию | Назначение |
|---|---|---|
| `-addr` | `:8080` | адрес прослушивания |
| `-db` / `DL_DB` | — (обязателен) | DSN PostgreSQL |
| `-media` / `DL_MEDIA` | `./media` | каталог загруженных файлов (аватары, вложения, звуки) |
| `-secret` / `DL_SECRET` | пусто | общий секрет: все `/api/*` и `/ws` требуют его |
| `-import-legacy` | — | путь к старому `data.json` для миграции |
| `TURN_URL`, `TURN_USER`, `TURN_PASS` | — | опционально TURN для сложного NAT |

Файлы из `DL_MEDIA` раздаются по `/files/<имя>`.

## Безопасность

- **Общий секрет.** Если задан `-secret` / `DL_SECRET`, сервер отклоняет с `401 bad secret` любой запрос `/api/*`, `/ws` и `/files/*` без заголовка `X-DL-Secret` (или `?secret=`). Сравнение — `subtle.ConstantTimeCompare`. `OPTIONS` (CORS preflight) пропускается. Без секрета сервер открыт для всех.
- Пароли — bcrypt, токены — случайные, хранятся в таблице `tokens`. Несколько токенов на пользователя (по одному на устройство), вход с нового устройства не ломает сессии старых.
- Сервер говорит по HTTP (REST + WS). Наружу — за HTTPS-прокси (Caddy/nginx), проксировать `/api/*`, `/ws`, `/files/*`.
- Пароль постгреса и секрет не хранить в репозитории: только env.

## Docker

```bash
docker build -t vibecord-server .
docker run -d --name vibecord \
  -p 8080:8080 \
  -v vibecord-media:/data \
  -e DL_DB='postgres://vibecord:pass@host:5432/vibecord?sslmode=disable' \
  -e DL_MEDIA=/data/media \
  -e DL_SECRET=change-me \
  vibecord-server
```

## systemd

Бинарник в `/opt/vibecord/`, юнит — `deploy/discord-lite.service` (поправь `DL_DB` и `DL_MEDIA`):

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now discord-lite
```

## REST API

Защищённые ручки требуют `Authorization: Bearer <token>`; при заданном секрете — ещё и `X-DL-Secret`.

| Метод | Путь | Назначение |
|---|---|---|
| POST | `/api/auth/register` | `{username,password}` → `{token,user}` |
| POST | `/api/auth/login` | `{username,password}` → `{token,user}` (новый токен, старые живы) |
| GET | `/api/me` | пользователь, серверы, DM, счётчики непрочитанных |
| PATCH | `/api/me/profile` | `{avatar,accent,banner,bio}` |
| POST | `/api/me/avatar` | multipart-загрузка аватарки |
| GET | `/api/users/{id}` | публичный профиль |
| POST | `/api/guilds` | создать сервер (`#general` + `🔊 General`, роли `@everyone` и `Админ`) |
| POST | `/api/guilds/join` | `{code}` |
| GET | `/api/guilds/{id}` | сервер: каналы, роли, участники, мои права |
| POST | `/api/guilds/{id}/invite` | перегенерировать инвайт |
| POST | `/api/guilds/{id}/channels` | создать канал |
| PATCH | `/api/channels/{id}` | имя, позиция, `overwrites` |
| DELETE | `/api/channels/{id}` | удалить канал |
| POST | `/api/guilds/{id}/roles` | создать роль |
| PATCH | `/api/roles/{id}` | имя/цвет/права роли |
| DELETE | `/api/roles/{id}` | удалить роль |
| PATCH | `/api/guilds/{id}/members/{userId}` | назначить роли участнику (`roleIds`) |
| GET | `/api/channels/{id}/messages?before=` | последние 100 сообщений с вложениями |
| POST | `/api/channels/{id}/read` | отметить канал прочитанным |
| POST | `/api/upload` | multipart-вложение → `{id,url,...}` |
| GET | `/api/dms` | список диалогов |
| POST | `/api/dms/{userId}` | открыть/создать диалог |
| GET | `/api/dms/{id}/messages` | сообщения диалога |
| POST | `/api/dms/{id}/read` | отметить диалог прочитанным |
| GET | `/api/guilds/{id}/soundboard` | список звуков |
| POST | `/api/guilds/{id}/soundboard` | загрузка звука (multipart, до 2 МБ) |
| DELETE | `/api/soundboard/{id}` | удалить звук |
| GET | `/api/ice` | ICE-серверы |

### Права (битовая маска)

`ViewChannel 1`, `ReadHistory 2`, `SendMessages 4`, `AttachFiles 8`, `ManageMessages 16`, `Connect 32`, `Speak 64`, `Stream 128`, `UseSoundboard 256`, `ManageChannels 512`, `ManageRoles 1024`, `ManageGuild 2048`, `Administrator 4096`.

`@everyone` по умолчанию: `495` (все, кроме прав управления). `Админ` — `8191`.
`overwrites` канала: `{"roles":{"<roleId>":{"allow":N,"deny":M}},"members":{...}}`.

## WebSocket `/ws?token=<token>&secret=<secret>`

Клиент → сервер:

```jsonc
{"type":"text","channelId":"...","content":"привет","attachmentIds":["..."]}
{"type":"dm","dmId":"...","content":"...","attachmentIds":[]}
{"type":"voice_join","channelId":"..."}
{"type":"voice_leave"}
{"type":"voice_state","channelId":"...","mic":true,"cam":false,"screen":true}
{"type":"signal","to":"<userId>","data":{ /* offer/answer/candidate */ }}
{"type":"sound_play","soundId":"...","channelId":"..."}
{"type":"ping"}
```

Сервер → клиент:

```jsonc
{"type":"message","channelId":"...","message":{...}}
{"type":"dm_message","dmId":"...","message":{...}}
{"type":"voice_update","channelId":"...","participants":[{userId,username,mic,cam,screen}]}
{"type":"voice_taken","channelId":"..."}
{"type":"sound_play","guildId":"...","channelId":"...","sound":{...},"userId":"...","username":"..."}
{"type":"soundboard_update","guildId":"...","sounds":[...]}
{"type":"signal","from":"<userId>","data":{...}}
{"type":"guild_update","guild":{...}}
{"type":"channel_update","channel":{...}}
{"type":"channel_delete","channelId":"..."}
{"type":"error","message":"..."}
```

Права проверяются на сервере: `SendMessages`/`AttachFiles` — при отправке, `Connect` — при `voice_join`, `Speak`/`Stream` — при `voice_state`, `UseSoundboard` — при загрузке и воспроизведении звука.

## Ограничения

- **Mesh-архитектура**: медиа идёт напрямую между участниками (N−1 потоков на каждого). Комфортно 2–4 человека с активным видео; для 10+ нужен SFU.
- **TURN**: за симметричным NAT / мобильным интернетом без TURN соединение может не подняться — подними coturn и задай `TURN_*`.
- Медиа/аудио вложения лежат на диске сервера (`DL_MEDIA`), бэкап — вместе с базой.
