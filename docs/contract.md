# Contrato de ingesta Vetter

> Generado por `veterinaria-gachen/scripts/vetter-contract.mjs`. **No editar a
> mano**: se pisa. Regenerar en `veterinaria-gachen` con `pnpm vetter:contract`.
>
> Origen: `veterinaria-gachen@df5e60ea5b5c` (2026-12-22).
> Versión del contrato: **3**.

Este documento es lo que el agente de la PC necesita. El mapeo de las filas
(`tutors`, `pets`, `visits`, `preventives`) vive en el Worker, no acá: el
agente manda las filas crudas de la lista blanca y el hash.

## Endpoint

```
POST /api/sync/vetter
GET  /api/sync/vetter
```

- **Auth**: `Authorization: Bearer <secreto de instalación>`. El secreto lo
  crea un superadmin en el panel (Equipo → Dispositivos) y se muestra una sola
  vez. Empieza con `vgs_`, es revocable y no sirve para el panel.
  Sin el header, o con uno inválido o revocado, responde `401`.
- **GET** es público y devuelve `{ "ok": true, "contract": 3 }`.
  Sirve para verificar desde la PC que el endpoint está vivo, sin credencial.
- **Content-Type**: `application/json`.

## Lote

```json
{
  "rows": [
    {
      "tabla": "PACIENTES",
      "vetter_id": "1524/2",
      "row_key": "1524/2",
      "hash": "9f2c…",
      "deleted": false,
      "data": { "NOMBRE": "Toby", "ESPECIE": "Canino" }
    }
  ]
}
```

- Hasta **200 filas** por request y **1.000.000 bytes** de body.
- `row_key` (opcional): identifica la fila en la zona de llegada. Si falta, se
  usa `vetter_id`. Vetter tiene filas con el mismo `CODIGOPACI` (3) y visitas
  con el mismo `CODIGO+FECHA` (3): viajan con `vetter_id#2`, y la viva se queda
  la clave base. Las dos se guardan.
- `data` es un **objeto** JSON: las columnas del DBF tal como vienen, ya
  decodificadas a UTF-8. No se manda el nombre de la tabla adentro de `data`.
- `deleted`: `true` si el registro está marcado como borrado en el DBF.
- `hash`: ver [Hash](#hash). Entre 1 y 128 caracteres.
- `agent_error` (opcional): lo que falló en la PC antes de armar el lote
  (DBF bloqueado, sin red). Se guarda truncado y se ve en el panel.
- `agent_version` (opcional): versión del binario, por ejemplo `"0.3.8"`.
- `run` (opcional): resumen de la corrida. Va solo en el POST final
  (heartbeat). Si viene mal armado, el Worker lo ignora y procesa el lote
  igual. Ver [Corrida](#corrida).

### Lista blanca

Solo se aceptan estas tablas. Cualquier otra fila se **rechaza y se cuenta**;
no tira el lote entero.

- `CLIENTES`
- `PACIENTES`
- `VACUNAS`
- `VISITAS`
- `ADJUNTOS`

## Respuesta

```json
{
  "received": 0,
  "unchanged": 0,
  "changed": 0,
  "duplicated": 0,
  "applied": 0,
  "ambiguous": 0,
  "rejected": 0,
  "run_recorded": false
}
```

Claves: `received`, `unchanged`, `changed`, `duplicated`, `applied`, `ambiguous`, `rejected`, `run_recorded`.

- `received`: filas del body.
- `unchanged`: filas válidas que no cambiaron de hash ni de `deleted`.
- `changed`: filas insertadas o actualizadas.
- `duplicated`: filas repetidas dentro del lote (gana la última).
- `applied`: filas proyectadas al dominio. **En el paso 1 siempre 0.**
- `ambiguous`: filas que no se pudieron enlazar sin adivinar. **En el paso 1
  siempre 0.**
- `rejected`: filas inválidas o de tabla fuera de la lista blanca.
- `run_recorded` (opcional): `true` si el Worker guardó el `run` de esta
  corrida; si falta o es `false`, el agente no limpia el `gap`.

Cierra siempre: `received = unchanged + changed + duplicated + rejected`.

Si el mismo lote se manda dos veces, la segunda devuelve todo en `unchanged` y
no escribe nada. **No se puede usar `applied` para saber si el lote llegó**:
para eso está `received`.

## Corrida

El POST final de cada corrida (el heartbeat vacío) puede llevar `run`:

```json
{
  "rows": [],
  "agent_version": "0.3.8",
  "run": {
    "started_at": "2026-12-22T15:00:03Z",
    "duration_ms": 8120,
    "result": "ok",
    "stage": "sync",
    "revision": "9c8f988",
    "rows": { "sent": 12, "confirmed": 12 },
    "outbox": 0,
    "warnings": [],
    "update": {
      "checked_at": "2026-12-22T14:55:00Z",
      "outcome": "up_to_date",
      "target": "0.3.8",
      "attempts": 0,
      "pending": false
    },
    "gap": { "runs": 0, "from": "2026-12-22T12:00:00Z", "to": "2026-12-22T15:00:00Z", "stage": "endpoint" }
  }
}
```

- `result`: `ok`, `partial` o `failed`.
- `stage`: etapa donde falló o terminó (`share`, `contract`, `snapshot`,
  `sync`, `secret`, `unauthorized`, `endpoint`, `interrupted`).
- `revision`: commit corto del binario (`vcs.revision`), independiente del
  número de versión.
- `update`: último chequeo del auto-update: `checked_at`, `outcome`, `target`,
  `attempts` y `pending`.
- `gap`: corridas que no pudieron avisar al Worker desde el último contacto.
- `error`: motivo cerrado y sin rutas; los detalles quedan en el log local de
  la PC.
- El Worker guarda la última historia en `vetter_runs` (retención 30 días). Un
  `started_at` repetido no duplica la fila.

## Heartbeat

Toda request autenticada actualiza la instalación: último contacto, versión y
último error. Un lote vacío también cuenta: es cómo la PC dice "estoy vivo"
cuando no hay cambios; es el único que limpia `last_error` y el único que
puede traer `run`. Un lote con filas no pisa el error anterior ni los conteos
del último lote con datos. Un 401 no escribe nada y queda en el log del Worker.

## Códigos

| Código | Cuándo | Qué hace el agente |
|---|---|---|
| `200` | Lote procesado, con o sin rechazos | Leer los conteos; si hay `rejected`, revisar el log del Worker |
| `400` | Body que no es JSON, o más de 200 filas | No reintentar: el lote está mal armado |
| `401` | Falta el secreto, no existe o está revocado | No reintentar: revisar el pareo o pedir un dispositivo nuevo |
| `413` | Body de más de 1.000.000 bytes | Partir el lote y reintentar |
| `500` | Falló D1 | Reintentar con backoff |

## Tabla de llegada

Es lo único que el Worker guarda en el paso 1. `data_json` es el `data` de la
fila. `received_at` es la última vez que **cambió el contenido**, no la última
vez que el agente lo mandó.

```sql
CREATE TABLE "vetter_rows" (
  source_table TEXT NOT NULL,
  row_key TEXT NOT NULL,
  vetter_id TEXT NOT NULL,
  hash TEXT NOT NULL,
  data_json TEXT NOT NULL,
  deleted INTEGER NOT NULL DEFAULT 0 CHECK (deleted IN (0, 1)),
  received_at TEXT NOT NULL,
  applied_at TEXT,
  status TEXT NOT NULL DEFAULT 'pendiente'
    CHECK (status IN ('pendiente', 'aplicado', 'ambiguo')),
  reason TEXT,
  PRIMARY KEY (source_table, row_key)
) WITHOUT ROWID;
```

## Hash

El servidor no calcula el hash: lo usa para decidir si la fila cambió. Dos
versiones del agente tienen que canonicalizar **igual**, o la primera corrida
después de actualizar reescribe toda la tabla.

Regla v1:

1. Una fila del DBF se convierte en un objeto con los nombres de campo del DBF,
   recortando los espacios de relleno de los campos carácter.
2. Los valores van tipados: texto como string, números como number, fechas como
   `"AAAA-MM-DD"`, fecha y hora (`T`, como la de `visitas.FECHA`) como
   `"AAAA-MM-DDTHH:MM:SS"` en hora local de la clínica y sin zona, lógicos como
   `0`/`1`. Un campo vacío es `null`, nunca `""`.
3. Se agrega `{"deleted": 0|1}` al objeto antes de hashear.
4. Se serializa con las claves **ordenadas alfabéticamente**, sin espacios.
5. `sha256` de ese UTF-8, en hexadecimal minúscula.

Si el encoding del DBF es CP850 o 1252, la decodificación a UTF-8 pasa **antes**
del hash: el hash nunca se calcula sobre bytes crudos.

Cualquier cambio en esta regla es un cambio de contrato: sube
`CONTRACT_VERSION` y obliga a un volcado completo.
