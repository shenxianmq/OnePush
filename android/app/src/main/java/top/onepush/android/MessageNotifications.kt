package top.onepush.android

import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.RingtoneManager
import android.util.Log
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONObject
import java.io.IOException

internal class MessageNotifications(
    private val context: Context,
    server: String,
    private val http: OkHttpClient
) {
    private val base = server.toHttpUrl()
    private val images = Dispatchers.IO.limitedParallelism(2)
    private val channel = NotificationChannel("messages", "消息", NotificationManager.IMPORTANCE_HIGH).apply {
        enableVibration(true)
        setSound(RingtoneManager.getDefaultUri(RingtoneManager.TYPE_NOTIFICATION), Notification.AUDIO_ATTRIBUTES_DEFAULT)
        context.manager.createNotificationChannel(this)
    }

    @SuppressLint("MissingPermission")
    fun show(scope: CoroutineScope, msg: JSONObject) {
        val id = msg.getString("id")
        val group = msg.getString("group")
        val title = msg.getString("title")
        val text = msg.getString("body").replace(Regex("\\|\\|[^|]+\\|\\|"), "••••")
        val target = Intent(context, MainActivity::class.java).apply {
            data = android.net.Uri.parse("one://message/$id")
            putExtra("channel", msg.getString("channel_id"))
            putExtra("clickId", id)
        }
        val tap = PendingIntent.getActivity(context, 0, target,
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        val builder = Notification.Builder(context, channel.id)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(if (title.startsWith(group, ignoreCase = true)) title else "$group · $title")
            .setContentText(text)
            .setStyle(Notification.BigTextStyle().bigText(text))
            .setContentIntent(tap)
            .setOnlyAlertOnce(true)
            .setAutoCancel(true)
        context.manager.notify(id, 2, builder.build())
        scope.launch(images) {
            val icon = bitmap(msg.getString("icon"), 192)
            val picture = bitmap(msg.getString("image"), 1024)
            if (icon == null && picture == null) return@launch
            if (icon != null) builder.setLargeIcon(icon)
            if (picture != null) builder.setStyle(Notification.BigPictureStyle().bigPicture(picture).setSummaryText(text))
            withContext(Dispatchers.Main) {
                if (context.manager.activeNotifications.any { it.tag == id }) {
                    context.manager.notify(id, 2, builder.build())
                }
            }
        }
    }

    private fun bitmap(path: String, limit: Int): Bitmap? {
        if (path.isEmpty()) return null
        val url = base.resolve(path) ?: return null
        return try {
            http.newCall(Request.Builder().url(url).build()).execute().use { response ->
                if (!response.isSuccessful) return null
                val source = response.body!!.source()
                val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
                BitmapFactory.decodeStream(source.peek().inputStream(), null, options)
                options.inJustDecodeBounds = false
                options.inSampleSize = 1
                while (maxOf(options.outWidth, options.outHeight) / options.inSampleSize > limit) {
                    options.inSampleSize *= 2
                }
                BitmapFactory.decodeStream(source.inputStream(), null, options)
            }
        } catch (e: IOException) {
            Log.w("One", "Notification image unavailable", e)
            null
        }
    }
}
