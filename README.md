# cron-checker

Централизованный учёт cron-задач и systemd-таймеров на Linux-хостах.

Push-модель: **агент** периодически собирает состояние cron на своём хосте и
отправляет (POST) его на центральный **сервер**. Сервер принимает отчёты,
хранит историю в SQLite и отрисовывает Web UI. Один общий секрет
(shared secret) в заголовке `Authorization: Bearer <token>`.

- Сервер — единственный Docker-контейнер (Go + SQLite + встроенный Web UI).
- Агент — статический Go-бинарник, ставится на хост напрямую или через
  systemd unit (RedOS/RHEL/Debian/Ubuntu).

## Архитектура

```
┌─────────────────┐  POST /api/v1/report (Bearer)  ┌──────────────┐
│ cron-checker-   │ ─────────────────────────────▶ │  cron-checker │
│ agent (Linux)   │   каждые COLLECT_INTERVAL      │  server       │
│ читает crontab, │                                │  (docker)     │
│ cron.d, timers  │                                │  SQLite + UI  │
└─────────────────┘                                └──────────────┘
```

- Агент сам инициирует отправку: сразу при старте и далее каждые
  `collect_interval` (по умолчанию 5 мин). Одна попытка на цикл, без
  retry-штормов: при ошибке — ждёт следующего тика.
- Авторегистрация: агент появляется в вебе при первом отчёте (идентификация
  по паре hostname+ip). Инвентарь в конфиге сервера не нужен.
- Сервер помечает агента `offline`, если его последний отчёт старше
  `agent_offline_after` (по умолчанию 15m). Удаление агента — кнопкой
  **Delete agent** в вебе или `DELETE /api/v1/agents/{id}`.
- Агент также поднимает локальный HTTP (`:9300`): `/healthz` и `/metrics`
  для Prometheus, `/api/v1/cron` (с токеном) для отладки.

## Быстрый старт

### Сервер (docker compose)

Compose использует готовый образ (секция `build` отсутствует) — перед
запуском образ нужно собрать или загрузить:

```bash
make docker-image            # собрать cron-checker-server:latest
# либо загрузить готовый архив:
docker load -i cron-checker-server-0.2.0.tar

cd deploy
cp config.example.yaml config.yaml   # задать token!
docker compose up -d
```

UI: http://localhost:8090 · `/healthz` · `/metrics`.

### Агент (Linux)

```bash
# вариант 1: бинарник
CRON_SERVER_URL=http://<server>:8090 CRON_AGENT_TOKEN=<тот же токен> \
  ./cron-checker-agent-linux-amd64

# вариант 2: пакет (создаёт systemd unit и /etc/cron-checker/agent.yaml)
sudo dpkg -i cron-checker-agent_0.2.0_amd64.deb   # или rpm -i …
sudoedit /etc/cron-checker/agent.yaml             # server_url и token
sudo systemctl restart cron-checker-agent
```

Конфиг агента `/etc/cron-checker/agent.yaml`:

```yaml
server_url: "http://192.168.0.10:8090"
token: "same-as-server"
collect_interval: 5m     # как часто собирать cron и отправлять на сервер
listen: ":9300"
log_level: info
```

Файл опционален: если его нет, работают env-переменные и флаги. Приоритет
каждого параметра: **флаг > env > конфиг-файл > значение по умолчанию**.

После первого успешного push хост сам появится в вебе — ничего добавлять
на сервере не нужно.

### Сборка из исходников

```bash
make build                  # бинарники в bin/ (без CGO)
make build-linux-amd64      # кросс-сборка под Linux
make build-linux-arm64
make test / make vet
make package-deb            # требует nfpm: https://nfpm.goreleaser.com
make package-rpm
make docker-image
```

## Установка агента на RedOS

Юнит `deploy/cron-checker-agent.service` — обычный systemd, совместим с RedOS 7.x/8.x:

```bash
sudo rpm -i cron-checker-agent-0.2.0-1.x86_64.rpm
sudoedit /etc/cron-checker/agent.yaml   # server_url: ..., token: ...
sudo systemctl enable --now cron-checker-agent
sudo systemctl status cron-checker-agent
```

Агент должен работать от root (читает crontab всех пользователей и
`/var/spool/cron*`). Бинарник статический (`CGO_ENABLED=0`), зависимостей нет.

## Что собирает агент

1. `/var/spool/cron/crontabs/*` (Debian/Ubuntu) и `/var/spool/cron/*` (RHEL)
2. `/etc/crontab`, `/etc/cron.d/*`
3. `/etc/cron.hourly|daily|weekly|monthly/*` — **содержимое файлов**
   построчно (имя файла остаётся в колонке path, владелец — в user)
4. systemd timers: `systemctl list-timers --all --no-pager --output=json`
   + `OnCalendar=` из unit-файлов (`/etc/systemd/system`, `/usr/lib/systemd/system`)
5. `crontab -l -u <user>` для пользователей из `/etc/passwd`, у которых
   crontab **не найден** в spool-каталогах (fallback, чтобы не было дублей)

Строки крона **не парсятся** — хранится сырая строка (`raw_line`) + метаданные
(источник, путь, пользователь, номер строки). Секреты в строках не логируются
(уровень DEBUG).

## Web UI

- Тёмная тема, Go templates + HTMX + свой CSS, всё встроено в бинарник,
  без внешних CDN.
- `/` — таблица машин: hostname, IP, статус 🟢/🔴, last seen, число записей,
  число новых за 24ч, timezone. Клик — детальная страница.
- `/agents/{id}` — записи, сгруппированные по источникам; бейдж **NEW**
  для записей моложе 24ч (снимается кнопкой **Ack**); фильтры по source/user;
  кнопка истории — diff со предыдущим snapshot; кнопка **Delete agent** —
  удаление машины из БД вместе с записями и историей.
- Многострочные файлы (скрипты в `cron.weekly/` и т.п., а также файлы с
  несколькими заданиями: `/etc/crontab`, `cron.d`) показываются **одной
  сворачиваемой строкой**: имя файла, число строк и полный путь; клик
  раскрывает весь файл целиком в моноширинном блоке. Кнопка **Ack all**
  закрывает все строки файла разом.
- `/search?q=` — поиск по hostname, ip, user, path и тексту строки крона
  с подсветкой совпадений.
- Время хранится в UTC, отображается в timezone агента.

## HTTP API сервера

| Метод | Путь | Назначение |
|---|---|---|
| POST | `/api/v1/report` | приём отчёта агента (Bearer-токен, авторегистрация) |
| GET | `/` | UI: список машин |
| GET | `/agents/{id}` | UI: cron машины |
| POST | `/agents/{id}/delete` | UI: удалить машину (форма) |
| GET | `/agents/{id}/history` | UI: diff snapshots |
| GET | `/search?q=` | UI: поиск |
| GET | `/api/v1/agents` | JSON список агентов |
| GET | `/api/v1/agents/{id}/cron` | JSON entries (`?source=&user=&only_new=1`) |
| GET | `/api/v1/agents/{id}/history` | JSON snapshots (последние N) |
| DELETE | `/api/v1/agents/{id}` | удалить агента с записями и историей |
| POST | `/api/v1/entries/{id}/ack` | «закрыть» новую строку |
| POST | `/api/v1/entries/ack-block` | ack всех строк файла (`ids=1,2,3`) |
| GET | `/api/v1/search?q=` | JSON поиск |
| GET | `/healthz`, `/metrics` | health, Prometheus |

Агент: `GET /healthz`, `GET /metrics` (без авторизации),
`GET /api/v1/cron` (требует Bearer-токен, constant-time сравнение; отладочный).

## Конфигурация сервера

Единый YAML-файл (по умолчанию `/etc/cron-checker/server.yaml`, путь
переопределяется флагом `-config` или переменной окружения
`CRON_CHECKER_CONFIG`). Формат — `deploy/config.example.yaml`:

```yaml
listen: ":8090"                   # HTTP-адрес
db_path: /data/cron-checker.db    # файл SQLite
token: "secret"                   # = token в конфигах агентов (обязателен)
agent_offline_after: 15m          # отчёт старше — агент offline (~3x collect_interval)
snapshot_retention_days: 7        # хранение сырых snapshot-JSON
removed_retention_hours: 72       # хранение записей со статусом removed
log_level: info
```

Агенты в конфиге не перечисляются — они регистрируются сами при первом
отчёте. Конфиг читается один раз при старте сервера.

## Переменные окружения

### Сервер

Сервер настраивается только конфиг-файлом выше (см. «Конфигурация
сервера»); переменные окружения не используются (кроме
`CRON_CHECKER_CONFIG` — путь к конфигу).

### Агент

Агент можно настроить тремя способами (по убыванию приоритета): флаги
командной строки, переменные окружения, YAML-конфиг
(`/etc/cron-checker/agent.yaml`, пример — `deploy/agent.config.example.yaml`).
См. «Быстрый старт → Агент».

| Переменная | По умолчанию | Описание |
|---|---|---|
| `CRON_SERVER_URL` | — | **обязателен**, базовый URL сервера (`http://server:8090`) |
| `CRON_AGENT_TOKEN` | — | **обязателен**, = `token` в конфиг-файле сервера |
| `LISTEN_ADDR` | `:9300` | адрес локального HTTP (`/healthz`, `/metrics`) |
| `COLLECT_INTERVAL` | `300s` (= `collect_interval`) | как часто агент собирает cron и пушит отчёт |
| `LOG_LEVEL` | `info` | slog |

## Метрики Prometheus

Сервер (`/metrics`):

```
cron_checker_agents_total{hostname,ip,status}          # 1 для текущего статуса каждого агента
cron_checker_agent_up{hostname,ip}
cron_checker_agent_last_seen_timestamp{hostname,ip}
cron_checker_entries_total{hostname,source,status}
cron_checker_new_entries_24h{hostname}
cron_checker_new_entry{hostname,ip,source,path}       # число новых записей в файле (≤24ч, не acked);
                                                      # 0 после Ack/истечения 24ч (серия не удаляется)
cron_checker_reports_total{hostname}                  # получено отчётов от агента
cron_checker_report_errors_total                      # отклонённые отчёты (битый JSON/ошибка БД)
```

Метрика `cron_checker_new_entry` агрегируется **по файлам**, а не по строкам:
многострочный скрипт в `cron.hourly` даёт одну серию со значением = числу
новых строк, а не серию на каждую строку. Для записей без пути (например,
systemd-таймер без unit-файла) в label `path` подставляется `raw_line`.

Агент (`/metrics`):

```
cron_checker_agent_up
cron_checker_agent_last_collect_timestamp
cron_checker_agent_entries_total{source}
cron_checker_agent_collect_errors_total
cron_checker_agent_push_errors_total
cron_checker_agent_last_push_timestamp
cron_checker_agent_http_requests_total{path,method,code}
```

Пример scrape-config (достаточно скрейпить только сервер — все данные
об агентах уже есть в его метриках):

```yaml
scrape_configs:
  - job_name: cron-checker-server
    static_configs:
      - targets: ["cron-checker:8090"]
```

Скрейпить агентов не обязательно: агент пушит данные на сервер сам.
Его локальный `/metrics` на `:9300` остаётся доступен опционально —
например, для алертинга на `cron_checker_agent_push_errors_total`
(агент не может доставить отчёт на сервер).

## Kubernetes (Helm)

В `helm-chart/` — чарт для деплоя **только сервера** в Kubernetes
(агенты остаются на Linux-хостах вне кластера и пушат отчёты на сервер).
Конфигурация сервера (`server.yaml`) рендерится в ConfigMap и монтируется
в контейнер, БД — на PVC. Ingress — Traefik (`ingress.className: traefik`).

```bash
helm install cron-checker ./helm-chart \
  --set token=my-secret \
  --set ingress.host=cron-checker.example.com
# или со своим values.yaml:
helm upgrade --install cron-checker ./helm-chart -f my-values.yaml
```

Перед установкой образ `cron-checker-server:latest` должен быть доступен
кластеру (например, `docker save … | docker load` на нодах или приватный
registry — см. `image.repository`/`image.tag` в `helm-chart/values.yaml`).

Важно: в push-модели агенты должны иметь сетевой доступ к серверу. Если
агенты вне кластера, опубликуйте сервис (NodePort/LoadBalancer или Ingress
для `/api/v1/report`) и укажите этот адрес в `server_url` агентов.

## Структура репозитория

```
├── cmd/server, cmd/agent     # точки входа
├── internal/agent            # сбор cron/systemd, pusher, кэш, метрики
├── internal/server           # HTTP API, UI, приём отчётов, diff, метрики
├── internal/store            # SQLite, миграции, fingerprint
├── internal/model            # общие типы
├── web/                      # templates + static (embed, HTMX локально)
├── deploy/                   # Dockerfile, compose, config-образцы (server+agent), systemd, nfpm, scripts
├── helm-chart/               # Helm-чарт сервера для Kubernetes (Traefik ingress, ConfigMap)
├── Makefile
└── README.md
```

## Решения по умолчанию (зафиксировано)

- Модуль Go: `github.com/example/cron-checker` (при публикации замените на
  свой путь).
- Push-модель: агенты сами отправляют отчёты на `POST /api/v1/report`;
  регистрация автоматическая по паре hostname+ip; удаление — через UI/API.
- Offline-детект: фоновый цикл сервера раз в минуту помечает `offline`
  агентов, чей последний отчёт старше `agent_offline_after` (15m).
- Маршрутизация — stdlib `net/http` ServeMux (Go 1.22+ pattern) на агенте,
  chi на сервере.
- Токен сравнивается через `crypto/subtle.ConstantTimeCompare`; токен
  существует только в конфиг-файле сервера и в конфигах агентов, в
  репозитории его нет.
- Удалённые записи помечаются `status=removed` и чистятся через
  `removed_retention_hours` конфига (по умолчанию 72ч).
- Healthcheck в контейнере: `cron-checker-server -healthcheck` (в образе
  нет curl, бинарник проверяет сам себя).
